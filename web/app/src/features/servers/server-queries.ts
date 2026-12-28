import type { ServerStatusState } from "@halvo/ws-types";
import {
  infiniteQueryOptions,
  type QueryClient,
  queryOptions,
  type UseInfiniteQueryResult,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useEffect, useRef } from "react";
import { api, problemCodeFromType, type Server, unwrap } from "@/lib/api";
import { DEFAULT_STALE_TIME_MS } from "@/lib/query-client";

export const SERVER_PAGE_SIZE = 25;
/** Polling interval while a command or a transition is in flight (SPEC-0001 § Behavior 5). */
export const SERVER_POLL_MS = 1_500;

export const serverKeys = {
  all: ["servers"] as const,
  list: () => [...serverKeys.all, "list"] as const,
  detail: (serverId: string) => [...serverKeys.all, "detail", serverId] as const,
};

export const serverListQueryOptions = infiniteQueryOptions({
  queryKey: serverKeys.list(),
  queryFn: ({ pageParam }) =>
    unwrap(
      api.GET("/api/client/servers", {
        params: {
          query: {
            limit: SERVER_PAGE_SIZE,
            ...(pageParam !== undefined ? { cursor: pageParam } : {}),
          },
        },
      }),
    ),
  initialPageParam: undefined as string | undefined,
  getNextPageParam: (page) => page.next_cursor ?? undefined,
});

/** What narrows `/servers` (TASK-0587): the ownership tab, the text search and the page size. */
export interface ServerListFilters {
  ownership?: "owner" | "others" | undefined;
  search?: string | undefined;
  /** The account's `servers_per_page`; the default page size otherwise. */
  pageSize: number;
}

/**
 * The list of `/servers` with its tab, search and page size (TASK-0587). The
 * unfiltered list at the default page size is the request of
 * `serverListQueryOptions` under its key, so the page and the command palette
 * share one cache entry; every
 * other combination has its own key under `serverKeys.list()`, so existing
 * invalidations still reach it.
 */
export function filteredServerListQueryOptions(filters: ServerListFilters) {
  const { ownership, search, pageSize } = filters;
  const unfiltered =
    ownership === undefined && search === undefined && pageSize === SERVER_PAGE_SIZE;
  // The same request as `serverListQueryOptions` under the same key when unfiltered.
  const queryKey: readonly unknown[] = unfiltered
    ? serverKeys.list()
    : [
        ...serverKeys.list(),
        { ownership: ownership ?? "all", search: search ?? "", limit: pageSize },
      ];
  return infiniteQueryOptions({
    queryKey,
    queryFn: ({ pageParam }: { pageParam: string | undefined }) =>
      unwrap(
        api.GET("/api/client/servers", {
          params: {
            query: {
              limit: pageSize,
              ...(ownership !== undefined ? { ownership } : {}),
              ...(search !== undefined ? { search } : {}),
              ...(pageParam !== undefined ? { cursor: pageParam } : {}),
            },
          },
        }),
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (page) => page.next_cursor ?? undefined,
  });
}

const UNRESOLVED_COMMAND = new Set(["pending", "sent", "accepted"]);

function isCommandOpen(server: Server): boolean {
  return server.last_command !== null && UNRESOLVED_COMMAND.has(server.last_command.status);
}

/**
 * Whether the server changes in a moment, so the page keeps refetching it.
 * `starting` alone does not say so: the start command ends at the start time
 * limit, and the server stays in `starting` until its started line appears.
 */
export function isServerSettling(server: Server): boolean {
  if (isCommandOpen(server)) return true;
  if (server.provisioning === "pending") return true;
  if (server.install_state === "pending" || server.install_state === "running") return true;
  if (isRestoring(server)) return true;
  return server.runtime_state === "stopping";
}

/**
 * Upper bound of the polling interval while a `command_lost` may still be
 * replaced, and while a server stays in `starting` without a command.
 */
export const LOST_COMMAND_MAX_POLL_MS = 30_000;
/** The daemon's resource report interval (SPEC-0004 D15). */
export const RESOURCE_REFRESH_MS = 30_000;

/**
 * `failed` with `command_lost` is provisional (SPEC-0001 D18, D25): a late
 * `CommandResult` or `Hello` entry replaces it with the real outcome.
 */
export function isCommandLost(server: Server): boolean {
  const command = server.last_command;
  return (
    command !== null &&
    command.status === "failed" &&
    command.error_type !== null &&
    problemCodeFromType(command.error_type) === "command_lost"
  );
}

/** Half the time since `since`, from `min` up to LOST_COMMAND_MAX_POLL_MS. */
function pollBackoff(since: number, now: number, min: number): number {
  const half = Math.max(0, now - since) / 2;
  return Math.min(LOST_COMMAND_MAX_POLL_MS, Math.max(min, Math.round(half)));
}

/**
 * How often the server page refetches: every 1.5 s while something is in
 * flight; for a server that stays in `starting`, a backoff that grows with the
 * time since its last command ended or its last run ended (a restart after a
 * crash has no command); for a provisional `command_lost`, the same with the
 * time since the command was marked lost, so a late result still shows up
 * without hammering the panel; otherwise never.
 */
export function serverPollInterval(server: Server, now: number): number | false {
  if (isServerSettling(server)) return SERVER_POLL_MS;
  // SPEC-0004 D55: a pending resource update settles within its 60 s deadline.
  if (server.pending_resource_update?.state === "pending") return SERVER_POLL_MS;
  const command = server.last_command;
  if (server.runtime_state === "starting") {
    const since = [command?.completed_at, server.last_exit?.occurred_at]
      .map((at) => Date.parse(at ?? ""))
      .filter((at) => !Number.isNaN(at));
    return since.length > 0 ? pollBackoff(Math.max(...since), now, SERVER_POLL_MS) : SERVER_POLL_MS;
  }
  if (!isCommandLost(server)) {
    // An uncertain update waits for the node's Hello; a running server gets a
    // new resource report every 30 s (D15). Both refresh at the report pace.
    if (server.pending_resource_update?.state === "uncertain") return RESOURCE_REFRESH_MS;
    // TASK-0653: a waiting start that is refused changes no state, so no console
    // frame announces its end. The next read is due when it may begin.
    if (server.pending_start != null) {
      const wait = Date.parse(server.pending_start.next_attempt_at ?? "") - now;
      return wait > 0
        ? Math.min(RESOURCE_REFRESH_MS, Math.max(SERVER_POLL_MS, wait))
        : RESOURCE_REFRESH_MS;
    }
    // A panel without SPEC-0004 sends no `resources` field; nothing to refresh then.
    return server.runtime_state === "running" && server.resources !== undefined
      ? RESOURCE_REFRESH_MS
      : false;
  }
  const since = Date.parse(command?.completed_at ?? command?.created_at ?? "");
  if (Number.isNaN(since)) return LOST_COMMAND_MAX_POLL_MS;
  return pollBackoff(since, now, 2 * SERVER_POLL_MS);
}

export function serverQueryOptions(serverId: string) {
  return queryOptions({
    queryKey: serverKeys.detail(serverId),
    queryFn: () =>
      unwrap(
        api.GET("/api/client/servers/{server_id}", { params: { path: { server_id: serverId } } }),
      ),
    // Refetch until the state or the command has settled (see serverPollInterval).
    refetchInterval: (query) =>
      query.state.data !== undefined ? serverPollInterval(query.state.data, Date.now()) : false,
    // The app default, stated here so the page does not repeat the route
    // loader's read on mount whatever the client's default is (WEB-06).
    staleTime: DEFAULT_STALE_TIME_MS,
    retry: false,
  });
}

/**
 * TASK-0473: when the page rereads the server after a state change the
 * console saw (ms after the frame); then the normal pace (serverPollInterval)
 * applies again. The daemon sends the frame as it journals the event, the
 * panel stores the state and the last exit when that event arrives and the
 * crash report (ServerRuntimeReport) after it, so a read right after the frame
 * can come too early. A fixed burst needs no clocks and no comparison of the
 * server's facts.
 */
export const STATUS_REFRESH_BURST_MS: readonly number[] = [1_500, 3_000, 6_000, 12_000, 24_000];

/**
 * TASK-0473: the `onStatus` handler for the console of server `serverId`.
 * Every status frame that changes the console's state starts the burst of
 * rereads of this server only (the first frame counts when it differs from
 * the cached server); a new change restarts it, so a crash loop keeps one
 * chain of timers. A change of server and unmounting clear it.
 */
export function useStatusRefreshBurst(serverId: string): (state: ServerStatusState) => void {
  const queryClient = useQueryClient();
  const timers = useRef<ReturnType<typeof setTimeout>[]>([]);
  const last = useRef<ServerStatusState | undefined>(undefined);
  useEffect(() => {
    // Bound to this server: its timers and last state end with it.
    void serverId;
    return () => {
      for (const timer of timers.current) clearTimeout(timer);
      timers.current = [];
      last.current = undefined;
    };
  }, [serverId]);
  return useCallback(
    (state: ServerStatusState) => {
      const key = serverKeys.detail(serverId);
      const previous = last.current ?? queryClient.getQueryData<Server>(key)?.runtime_state;
      last.current = state;
      if (previous === state) return;
      for (const timer of timers.current) clearTimeout(timer);
      timers.current = STATUS_REFRESH_BURST_MS.map((delay) =>
        setTimeout(() => {
          void queryClient.refetchQueries({ queryKey: key, exact: true, type: "active" });
        }, delay),
      );
    },
    [serverId, queryClient],
  );
}

/**
 * Route loader of every server page (audit WEB-06): starts reading the server
 * when the route matches or is preloaded on hover intent, in parallel with the
 * page's code chunk. It never blocks the navigation and never throws; the
 * page's `useQuery` picks up the same request and shows its own loading and
 * error states.
 */
export function prefetchServer(queryClient: QueryClient, serverId: string): void {
  void queryClient.prefetchQuery(serverQueryOptions(serverId));
}

export type PowerBlock =
  | "node_offline"
  | "provisioning_pending"
  | "provisioning_failed"
  | "installing"
  | "install_failed"
  | "stopping"
  | "starting"
  | "offline"
  | "restoring";

/** A restore is pending or running: the server is in its conflict state (SPEC-0006 D32). */
export function isRestoring(server: Pick<Server, "restore_state">): boolean {
  return server.restore_state === "pending" || server.restore_state === "running";
}

/**
 * The panel rules of SPEC-0001 § State machine and SPEC-0002 § Behavior 7, for
 * the buttons only: every action needs a ready server on an online node (D20);
 * `start` is not possible while the server installs, after a failed install or
 * while it is stopping; `stop` is never gated by the install. A server without
 * `install_state` (an M1 panel) is treated as installed. The panel enforces the
 * same rules (409 `server_installing` / `server_not_ready`).
 *
 * SPEC-0005 D31/D50: `restart` ends in a start, so it has the start gates
 * except "stopping" (a restart joins an open stop) and is busy while a start
 * is open. A server that is still `starting` after that can be restarted: its
 * started line may never match. `kill` has the stop gates and is pointless
 * when offline.
 */
export function powerBlocks(server: Server): {
  start?: PowerBlock;
  stop?: PowerBlock;
  restart?: PowerBlock;
  kill?: PowerBlock;
} {
  if (!server.node_online) {
    return {
      start: "node_offline",
      stop: "node_offline",
      restart: "node_offline",
      kill: "node_offline",
    };
  }
  if (server.provisioning === "pending") {
    return {
      start: "provisioning_pending",
      stop: "provisioning_pending",
      restart: "provisioning_pending",
      kill: "provisioning_pending",
    };
  }
  if (server.provisioning === "failed") {
    return {
      start: "provisioning_failed",
      stop: "provisioning_failed",
      restart: "provisioning_failed",
      kill: "provisioning_failed",
    };
  }
  // SPEC-0006 D32: power is refused while a restore is pending or running.
  if (isRestoring(server)) {
    return { start: "restoring", stop: "restoring", restart: "restoring", kill: "restoring" };
  }
  const kill = server.runtime_state === "offline" ? ("offline" as const) : undefined;
  const withKill = kill !== undefined ? { kill } : {};
  if (server.install_state === "pending" || server.install_state === "running") {
    return { start: "installing", restart: "installing", ...withKill };
  }
  if (server.install_state === "failed") {
    return { start: "install_failed", restart: "install_failed", ...withKill };
  }
  if (server.runtime_state === "stopping") return { start: "stopping", ...withKill };
  const starts =
    server.last_command?.action === "start" || server.last_command?.action === "restart";
  if (server.runtime_state === "starting" && starts && isCommandOpen(server)) {
    return { restart: "starting", ...withKill };
  }
  return withKill;
}

/**
 * TASK-0643: whether Stop is offered although the server is offline, because
 * its node starts it by itself and a stop cancels that. The node says so in
 * `pending_start` (TASK-0653).
 *
 * An older node does not, and the field is absent. Then this never means that a
 * start waits: the server's last exit was a crash after which the node decided
 * to restart it by itself, which may take up to a minute.
 *
 * What rules a waiting restart out is read from states, never from times (the
 * crash has the node's clock, a command the panel's): an exit somebody asked
 * for, or a stop or kill that has succeeded since. Every later start is a
 * command of its own, so a crash after it is not hidden by an old stop.
 *
 * A start that waits after a host restart leaves no trace of an older node.
 */
export function mayRestartByItself(server: Server): boolean {
  if (server.runtime_state !== "offline" || server.suspended === true) return false;
  if (server.pending_start !== undefined) {
    return server.pending_start !== null && powerBlocks(server).stop === undefined;
  }
  if (server.last_crash?.decision !== "restarted") return false;
  const exit = server.last_exit?.reason;
  if (exit !== undefined && exit !== "exited" && exit !== "out_of_memory") return false;
  const command = server.last_command;
  const kept =
    command !== null &&
    (command.action === "stop" || command.action === "kill") &&
    command.status === "succeeded";
  return !kept && powerBlocks(server).stop === undefined;
}

/**
 * Loads every page of an infinite list (the backend picker and the node's
 * server list need the whole list, not only the first page). Each loaded page
 * changes `dataUpdatedAt`, so the next one is requested even when React
 * batched away the render in which `isFetchingNextPage` was true (TASK-0230).
 */
export function useAllPages<T, E>(
  query: UseInfiniteQueryResult<T, E>,
): UseInfiniteQueryResult<T, E> {
  const { hasNextPage, isFetchingNextPage, isError, fetchNextPage, dataUpdatedAt } = query;
  useEffect(() => {
    if (dataUpdatedAt >= 0 && hasNextPage && !isFetchingNextPage && !isError) void fetchNextPage();
  }, [hasNextPage, isFetchingNextPage, isError, fetchNextPage, dataUpdatedAt]);
  return query;
}
