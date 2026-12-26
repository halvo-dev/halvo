// TASK-0434 AC-01..03: the dashboard's incident, first in the alert slot (above
// the security nudges). The nodes come from the node list the network panel
// reads (one cache entry); while one is silent the list is reread every 10 s,
// so its return shows as the recovery line. The affected servers come from
// the admin server list per silent node, for holders of admin.servers.read.
import { msg } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQueries } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  type AffectedServer,
  INCIDENT_POLL_MS,
  IncidentCallout,
  type IncidentNode,
  RecoveryLine,
  storedRecoveries,
  useConfirmedSilence,
  useMinuteNow,
  useRecoveries,
} from "@/components/incident-callout";
import { buttonVariants } from "@/components/ui/button";
import type { MapState } from "@/components/ui/state-mark";
import { NodeTroubleshootingSteps } from "@/features/nodes/node-card";
import { type NodeOptions, nodeListQueryOptions } from "@/features/nodes/node-queries";
import { type AdminServerListItem, api, type Node, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

/** Silent nodes whose servers are read; beyond them the total is a lower bound. */
const INCIDENT_NODES_READ = 10;
/** Servers per page (the API's page maximum). */
const INCIDENT_SERVER_LIMIT = 100;
/** Pages read per silent node; beyond them the total is a lower bound. */
const INCIDENT_SERVER_PAGES = 3;

/** A node that should report and does not: offline, and not in maintenance. */
export function isSilent(node: Pick<Node, "status" | "maintenance_mode">): boolean {
  return node.status === "offline" && node.maintenance_mode !== true;
}

const STATE_LABELS = {
  running: msg`Running`,
  starting: msg`Starting`,
  stopping: msg`Stopping`,
  offline: msg`Offline`,
  unknown: msg`State unknown`,
  suspended: msg`Suspended`,
} as const;

/** The map symbol and label of a server in the list (DESIGN.md "Status"). */
export function serverMark(server: Pick<AdminServerListItem, "runtime_state" | "suspended">): {
  state: MapState;
  label: keyof typeof STATE_LABELS;
} {
  if (server.suspended) return { state: "error", label: "suspended" };
  switch (server.runtime_state) {
    case "running":
      return { state: "running", label: "running" };
    case "starting":
    case "stopping":
      return { state: "starting", label: server.runtime_state };
    case "offline":
      return { state: "offline", label: "offline" };
    case "unknown":
      return { state: "offline", label: "unknown" };
  }
}

/** The servers of one silent node: up to `INCIDENT_SERVER_PAGES` pages; `more` when the rest was not read. */
async function readNodeServers(
  nodeId: string,
): Promise<{ servers: AdminServerListItem[]; more: boolean }> {
  const servers: AdminServerListItem[] = [];
  let cursor: string | undefined;
  for (let page = 0; page < INCIDENT_SERVER_PAGES; page += 1) {
    const result = await unwrap(
      api.GET("/api/application/servers", {
        params: {
          query: {
            node_id: nodeId,
            limit: INCIDENT_SERVER_LIMIT,
            ...(cursor !== undefined ? { cursor } : {}),
          },
        },
      }),
    );
    servers.push(...result.data);
    if (result.next_cursor === null) return { servers, more: false };
    cursor = result.next_cursor;
  }
  return { servers, more: true };
}

/** `nodes`: every page of the nodes, read once by the page (review B2: not only the first 25). */
export function DashboardIncidents({ nodes: all }: { nodes: NodeOptions }) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  // A second observer of the same list adds the poll while a node is silent;
  // an infinite query refetches every loaded page.
  useInfiniteQuery({
    ...nodeListQueryOptions,
    enabled: all.allowed,
    refetchInterval: (query) =>
      (query.state.data?.pages ?? []).some((page) => page.data.some(isSilent))
        ? INCIDENT_POLL_MS
        : false,
  });
  const nodes = all.nodes;
  const silent = nodes.filter(isSilent);
  const down: IncidentNode[] = silent.map((node) => ({
    id: node.id,
    name: node.name,
    since: node.last_seen_at,
    panelConfirmed: node.last_outage_started_at != null && node.last_outage_ended_at == null,
  }));
  const online = nodes.filter((node) => node.status === "online");
  // TASK-0455 review B1: the alarm needs this page's own confirmation
  // (AC-02b); a recovery line comes only from a finished stored window (D36).
  const confirmed = useConfirmedSilence(down);
  const now = useMinuteNow();
  const stored = storedRecoveries(
    online.map((node) => ({
      id: node.id,
      name: node.name,
      startedAt: node.last_outage_started_at,
      endedAt: node.last_outage_ended_at,
    })),
    now,
  );
  const { recoveries, dismiss } = useRecoveries(down, stored);

  // Review S2: a node's servers count only where the caller may read them.
  const readable = silent.filter((node) =>
    canPerform(user, "admin.servers.read", { nodeId: node.id }),
  );
  const read = readable.slice(0, INCIDENT_NODES_READ);
  const servers = useQueries({
    queries: read.map((node) => ({
      queryKey: ["admin", "incident", node.id, "servers"] as const,
      queryFn: () => readNodeServers(node.id),
      refetchInterval: INCIDENT_POLL_MS,
      retry: false,
    })),
  });
  // Shown only once every read has answered, so the count does not jump.
  // Review S1: a node not read, a page not read or a node outside the
  // caller's grants makes the total a lower bound ("at least"), never a zero.
  const loaded = servers.every((query) => query.isSuccess);
  const affected = loaded ? servers.flatMap((query) => query.data?.servers ?? []) : undefined;
  const hidden = readable.length < silent.length;
  const partial =
    hidden || read.length < readable.length || servers.some((query) => query.data?.more === true);
  const marks: AffectedServer[] | undefined = affected?.map((server) => {
    const mark = serverMark(server);
    return {
      id: server.id,
      name: server.name,
      state: mark.state,
      stateLabel: i18n._(STATE_LABELS[mark.label]),
    };
  });

  const [first] = silent;
  const name = first?.name;
  const openNode =
    first === undefined ? undefined : silent.length === 1 ? (
      <Link
        to="/admin/nodes/$nodeId"
        params={{ nodeId: first.id }}
        className={buttonVariants({ variant: "outline", size: "sm" })}
        aria-label={t`Open node: ${name}`}
      >
        <Trans>Open node</Trans>
      </Link>
    ) : (
      <Link to="/admin/nodes" className={buttonVariants({ variant: "outline", size: "sm" })}>
        <Trans>Open nodes</Trans>
      </Link>
    );

  return (
    <>
      <IncidentCallout
        scope="dashboard"
        nodes={down}
        confirmed={confirmed}
        affected={
          marks !== undefined
            ? { servers: marks, total: marks.length, atLeast: partial, hidden }
            : undefined
        }
        openNode={openNode}
        steps={<NodeTroubleshootingSteps />}
      />
      <RecoveryLine recoveries={recoveries} onDismiss={dismiss} />
    </>
  );
}
