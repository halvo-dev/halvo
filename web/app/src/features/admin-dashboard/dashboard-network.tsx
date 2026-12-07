// TASK-0266 (direction C "Nachtrelief"): the network part of the admin
// dashboard. Each node is drawn as terrain (one contour per 12.5 % CPU of the
// node's capacity, from GET …/nodes/{node_id}/stats); a node that is not
// online or has no sample shows the dashed outline. The relief is decorative:
// every figure's caption names the node and its load in text. The nodes
// table repeats the numbers with memory and the daemon version. TASK-0272:
// the rings ease between two readings (colour and opacity only, off under
// reduced motion).
import { useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQueries } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useSyncExternalStore } from "react";
import { LoadError } from "@/components/load-error";
import { buttonVariants } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { Relief, ReliefSkeleton } from "@/features/admin-dashboard/relief";
import {
  contourCount,
  meterTone,
  nodeCpuPercent,
  nodeMemory,
  reliefSeed,
} from "@/features/admin-dashboard/relief-model";
import { nodeKeys, nodeListQueryOptions } from "@/features/nodes/node-queries";
import { NODE_STATS_POLL_MS } from "@/features/nodes/node-remainder";
import { NodeStatusBadge } from "@/features/nodes/node-status-badge";
import { formatPercent } from "@/features/resources/resource-model";
import { api, type Node, type Schemas, unwrap } from "@/lib/api";
import { formatBytes, getUnitSystem, subscribeUnitSystem } from "@/lib/format";
import { cn } from "@/lib/utils";

/** Nodes the relief and the table show; the rest is one link away. */
export const DASHBOARD_NODES = 6;

type NodeSample = Schemas["NodeStatsSample"];

export interface NodeReading {
  node: Node;
  /** Stats are loading (first load only). */
  loading: boolean;
  samples: readonly NodeSample[] | undefined;
  cpu: number | undefined;
  memory: { used: number; total: number } | undefined;
}

/** The first page of nodes and the samples of the first few, shared by relief and table. */
export function useDashboardNodes() {
  const list = useInfiniteQuery(nodeListQueryOptions);
  const nodes = (list.data?.pages[0]?.data ?? []).slice(0, DASHBOARD_NODES);
  const stats = useQueries({
    queries: nodes.map((node) => ({
      queryKey: [...nodeKeys.detail(node.id), "stats"] as const,
      queryFn: () =>
        unwrap(
          api.GET("/api/application/nodes/{node_id}/stats", {
            params: { path: { node_id: node.id } },
          }),
        ),
      enabled: node.status === "online",
      refetchInterval: NODE_STATS_POLL_MS,
      retry: false,
    })),
  });
  const readings: NodeReading[] = nodes.map((node, index) => {
    const query = stats[index];
    const online = node.status === "online";
    const samples = online ? query?.data?.samples : undefined;
    return {
      node,
      loading: online && query?.isPending === true,
      samples,
      cpu: nodeCpuPercent(node, samples),
      memory: nodeMemory(samples),
    };
  });
  const more = (list.data?.pages[0]?.data.length ?? 0) > DASHBOARD_NODES || list.hasNextPage;
  return { list, readings, more };
}

export type DashboardNodes = ReturnType<typeof useDashboardNodes>;

function ReliefFigure({ reading }: { reading: NodeReading }) {
  const { t, i18n } = useLingui();
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const { node, cpu, memory, loading } = reading;
  const percent = cpu !== undefined ? formatPercent(cpu, i18n.locale, 0) : undefined;
  return (
    <figure
      className="m-0 flex min-w-0 flex-col items-center gap-1.5 border-t border-l border-dashed border-border-strong px-2.5 pt-3 pb-2.5"
      data-relief-node={node.id}
    >
      {loading ? (
        <ReliefSkeleton className="max-w-[9.5rem]" seed={reliefSeed(node.id)} />
      ) : (
        <Relief
          className="max-w-[9.5rem]"
          seed={reliefSeed(node.id)}
          rings={cpu === undefined ? undefined : contourCount(cpu)}
        />
      )}
      <figcaption className="grid min-w-0 justify-items-center gap-px text-center">
        <span translate="no" className="font-mono text-[0.78rem] font-medium break-all">
          {node.name}
        </span>
        {loading ? (
          <span className="text-sm text-muted-foreground">{t`Loading…`}</span>
        ) : percent !== undefined ? (
          <span className="text-lg font-[650] tracking-[-0.01em] tabular-nums">
            {t`${percent} CPU`}
          </span>
        ) : (
          <span className="text-sm font-semibold text-destructive">{t`No data`}</span>
        )}
        <span className="text-xs break-words text-muted-foreground">
          {memory !== undefined
            ? t`${formatBytes(memory.used, i18n.locale, units)} of ${formatBytes(memory.total, i18n.locale, units)} memory`
            : node.status === "online"
              ? t`Online`
              : node.status === "offline"
                ? t`Offline`
                : t`Waiting for enrollment`}
        </span>
      </figcaption>
    </figure>
  );
}

/** Fixed terrain seeds for the loading row (three nodes' worth). */
const SKELETON_SEEDS = [11, 23, 37] as const;

/** The relief row: up to six nodes on the sunken ground, hairline between them. */
export function NodeReliefRow({ nodes }: { nodes: DashboardNodes }) {
  const { t } = useLingui();
  const { list, readings } = nodes;
  if (list.isPending) {
    return (
      <div aria-busy="true" className="flex flex-col gap-1.5" data-relief="loading">
        {/* TASK-0434 AC-06 (G8): the terrain's shape, never a filled disc or
            the dashed "no data" outline, and the loading said in text. */}
        <div className="overflow-hidden rounded-xl bg-subtle">
          <div className="-mt-px -ml-px grid grid-cols-2 sm:grid-cols-3 xl:grid-cols-4">
            {SKELETON_SEEDS.map((seed) => (
              <div
                key={seed}
                className="flex flex-col items-center gap-1.5 border-t border-l border-dashed border-border-strong px-2.5 pt-3 pb-2.5"
              >
                <ReliefSkeleton className="max-w-[9.5rem]" seed={seed} />
                <Skeleton className="h-3 w-16" />
                <Skeleton className="h-4 w-12" />
              </div>
            ))}
          </div>
        </div>
        <p role="status" className="text-xs text-muted-foreground">
          {t`Loading the nodes…`}
        </p>
      </div>
    );
  }
  if (list.isError) {
    return (
      <LoadError
        title={t`The nodes could not be loaded`}
        error={list.error}
        onRetry={() => list.refetch()}
        data-relief="error"
      />
    );
  }
  if (readings.length === 0) {
    return (
      <EmptyState
        titleAs="h3"
        vignette="nodes"
        title={t`No node yet`}
        description={t`Servers run on nodes. Add a node and run the shown command on that machine.`}
        action={
          <Link to="/admin/nodes" className={buttonVariants({ variant: "outline" })}>
            {t`Add a node`}
          </Link>
        }
        data-relief="empty"
      />
    );
  }
  return (
    <div className="overflow-hidden rounded-xl bg-subtle" data-relief="nodes">
      {/* Dashed hairlines between the nodes; the grid's negative margin hides the outer ones. */}
      <div className="-mt-px -ml-px grid grid-cols-2 sm:grid-cols-3 xl:grid-cols-4">
        {readings.map((reading) => (
          <ReliefFigure key={reading.node.id} reading={reading} />
        ))}
      </div>
    </div>
  );
}

/** A small CPU meter under the number; decorative (the number is the text). */
function Meter({ percent }: { percent: number }) {
  const tone = meterTone(percent);
  return (
    <svg
      viewBox="0 0 100 4"
      preserveAspectRatio="none"
      aria-hidden="true"
      focusable="false"
      className="ml-auto block h-1 w-[4.5rem] overflow-hidden rounded-full"
    >
      <rect width="100" height="4" className="fill-track" />
      <rect
        width={Math.max(2, percent)}
        height="4"
        className={cn(
          tone === "danger"
            ? "fill-danger-solid"
            : tone === "warning"
              ? "fill-warning-solid"
              : "fill-neutral-solid",
        )}
      />
    </svg>
  );
}

/** The nodes as a table: state, CPU, memory and daemon version, numbers right-aligned. */
export function NodesTable({ nodes }: { nodes: DashboardNodes }) {
  const { t, i18n } = useLingui();
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const { list, readings } = nodes;
  if (list.isPending) {
    return (
      <div aria-busy="true" className="flex flex-col divide-y" data-nodes-table="loading">
        {[0, 1, 2].map((key) => (
          <div key={key} className="flex items-center gap-4 py-3">
            <Skeleton className="h-4 w-24" />
            <Skeleton className="h-4 w-16" />
            <Skeleton className="ml-auto h-4 w-12" />
            <Skeleton className="h-4 w-20" />
          </div>
        ))}
      </div>
    );
  }
  // The relief above already shows the error and the empty state.
  if (list.isError || readings.length === 0) return null;
  return (
    <div className="relative -mx-1 overflow-x-auto px-1">
      <Table aria-label={t`Nodes`} className="min-w-[36rem]" data-nodes-table="">
        <TableHeader>
          <TableRow className="hover:bg-transparent">
            <TableHead>{t`Node`}</TableHead>
            <TableHead>{t`State`}</TableHead>
            <TableHead numeric>{t`CPU`}</TableHead>
            <TableHead numeric>{t`Memory`}</TableHead>
            <TableHead>{t`Daemon`}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {readings.map(({ node, cpu, memory, loading }) => (
            <TableRow key={node.id} data-node-row={node.id}>
              <th scope="row" className="px-3 py-2.5 text-left align-middle font-normal">
                <Link
                  to="/admin/nodes/$nodeId"
                  params={{ nodeId: node.id }}
                  translate="no"
                  className="rounded-sm font-mono text-[0.8125rem] font-medium break-all hover:text-primary"
                >
                  {node.name}
                </Link>
              </th>
              <TableCell className="whitespace-nowrap">
                <NodeStatusBadge status={node.status} />
              </TableCell>
              <TableCell numeric>
                {cpu !== undefined ? (
                  <span className="flex flex-col items-end gap-1">
                    {formatPercent(cpu, i18n.locale, 0)}
                    <Meter percent={cpu} />
                  </span>
                ) : loading ? (
                  <Skeleton className="ml-auto h-4 w-10" />
                ) : (
                  <>
                    <span aria-hidden="true">—</span>
                    <span className="sr-only">{t`No data`}</span>
                  </>
                )}
              </TableCell>
              <TableCell numeric>
                {memory !== undefined ? (
                  `${formatBytes(memory.used, i18n.locale, units)} / ${formatBytes(memory.total, i18n.locale, units)}`
                ) : loading ? (
                  <Skeleton className="ml-auto h-4 w-16" />
                ) : (
                  <>
                    <span aria-hidden="true">—</span>
                    <span className="sr-only">{t`No data`}</span>
                  </>
                )}
              </TableCell>
              <TableCell>
                <span translate="no" className="font-mono text-[0.8125rem] break-all">
                  {node.daemon_version ?? "—"}
                </span>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  );
}
