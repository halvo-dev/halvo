import { infiniteQueryOptions, queryOptions, useInfiniteQuery } from "@tanstack/react-query";
import { useAllPages } from "@/features/servers/server-queries";
import { api, type Node, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

export const NODE_PAGE_SIZE = 25;
/** The node page polls the node while it waits for the daemon (SPEC-0001 § Behavior 3.6). */
export const NODE_POLL_MS = 2_000;

export const nodeKeys = {
  all: ["nodes"] as const,
  list: () => [...nodeKeys.all, "list"] as const,
  detail: (nodeId: string) => [...nodeKeys.all, "detail", nodeId] as const,
};

/** The node list, filtered to the nodes that carry every tag in `tags` (SPEC-0014 D20). */
export function nodeListQueryOptionsFor(tags: readonly string[] = []) {
  return infiniteQueryOptions({
    queryKey: [...nodeKeys.list(), ...(tags.length > 0 ? [{ tags: tags.join(",") }] : [])],
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/api/application/nodes", {
          params: {
            query: {
              limit: NODE_PAGE_SIZE,
              ...(pageParam !== undefined ? { cursor: pageParam } : {}),
              ...(tags.length > 0 ? { tags: tags.join(",") } : {}),
            },
          },
        }),
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (page) => page.next_cursor ?? undefined,
    retry: false,
  });
}

export const nodeListQueryOptions = nodeListQueryOptionsFor();

export interface NodeOptions {
  /** The caller may list nodes (admin.nodes.read on any node). */
  allowed: boolean;
  nodes: readonly Node[];
  /** The first page or a later one is still loading. */
  loading: boolean;
  failed: boolean;
  /** The error of the failed page load. */
  error: unknown;
  retry: () => void;
}

/**
 * Every node, for the node pickers and filters (audit WEB-08, TASK-0109
 * review F2, F3, F7): `listNodes` needs admin.nodes.read and pages, so every
 * page is loaded (bounded: ≤ 256 nodes) instead of offering only the first
 * one, and loading, failure and missing permission stay apart from "there is
 * no node". The only node list loader outside the node list page, which
 * shares its cache. `enabled: false` defers the load (a closed dialog).
 */
export function useAllNodes(enabled = true): NodeOptions {
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.nodes.read");
  const query = useAllPages(
    useInfiniteQuery({ ...nodeListQueryOptions, enabled: enabled && allowed }),
  );
  return {
    allowed,
    nodes: query.data?.pages.flatMap((page) => page.data) ?? [],
    loading: enabled && allowed && !query.isError && (query.isPending || query.hasNextPage),
    failed: query.isError,
    error: query.error,
    retry: () => void query.refetch(),
  };
}

/**
 * Whether the daemon has connected with the enrollment that was just shown:
 * the node is online and its `enrolled_at` differs from the value it had when
 * the token was issued (null for a new node). Assumes the panel updates
 * `enrolled_at` on every successful `Enroll`, including re-enrollment.
 */
export function isEnrollmentConnected(node: Node, enrolledAtBefore: string | null): boolean {
  return (
    node.status === "online" && node.enrolled_at !== null && node.enrolled_at !== enrolledAtBefore
  );
}

export function nodeEnrollmentQueryOptions(nodeId: string, enrolledAtBefore: string | null) {
  return queryOptions({
    queryKey: nodeKeys.detail(nodeId),
    queryFn: () =>
      unwrap(
        api.GET("/api/application/nodes/{node_id}", { params: { path: { node_id: nodeId } } }),
      ),
    refetchInterval: (query) =>
      query.state.data !== undefined && isEnrollmentConnected(query.state.data, enrolledAtBefore)
        ? false
        : NODE_POLL_MS,
    // Keep polling through a transient error while the admin runs the command.
    refetchIntervalInBackground: true,
    retry: false,
  });
}

/** Refresh interval of the node page: the daemon reports every 30 s (SPEC-0004 D15). */
export const NODE_DETAIL_POLL_MS = 30_000;

/** One node with its SPEC-0004 facts, checks, cores, usage and allocation (admins). */
export function nodeQueryOptions(nodeId: string) {
  return queryOptions({
    queryKey: [...nodeKeys.detail(nodeId), "resources"] as const,
    queryFn: () =>
      unwrap(
        api.GET("/api/application/nodes/{node_id}", { params: { path: { node_id: nodeId } } }),
      ),
    refetchInterval: NODE_DETAIL_POLL_MS,
    retry: false,
  });
}
