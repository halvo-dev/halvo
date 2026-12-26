import { Trans, useLingui } from "@lingui/react/macro";
import { useQueries } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ChevronRightIcon } from "lucide-react";
import { type ReactNode, useId, useSyncExternalStore } from "react";
import { UsageHistoryChart } from "@/components/charts/usage-history-chart";
import { LoadError } from "@/components/load-error";
import { Card, CardContent } from "@/components/ui/card";
import { selectClass } from "@/components/ui/control";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { UsageLevelIcon, usageLevel } from "@/components/ui/usage-meter";
import { DashboardPanel, WidgetLink } from "@/features/admin-dashboard/dashboard-panel";
import {
  DASHBOARD_NODES,
  latestReading,
  latestStoredMemory,
  type Metric,
  NODE_BUCKET_MS,
  type Reading,
  storedMemory,
  usageBuckets,
  usagePercent,
  usageWindow,
} from "@/features/admin-dashboard/dashboard-usage-model";
import { type NodeOptions, nodeKeys } from "@/features/nodes/node-queries";
import { NODE_STATS_POLL_MS } from "@/features/nodes/node-remainder";
import { NodeStatusBadge } from "@/features/nodes/node-status-badge";
import { formatNumber, formatPercent, STALE_AFTER_MS } from "@/features/resources/resource-model";
import { api, type Node, unwrap } from "@/lib/api";
import { formatBytes, formatDateTime, getUnitSystem, subscribeUnitSystem } from "@/lib/format";
import { cn } from "@/lib/utils";

/**
 * The nodes of the usage panel and the nodes table. At most six are read, the
 * online ones first, plus the one picked in the select; the queries share the
 * node page's cache entry.
 */
export function useDashboardNodes(list: NodeOptions, selected: string, now: number) {
  const nodes = list.allowed ? list.nodes : [];
  const node = nodes.find((entry) => entry.id === selected);
  const shown = [
    ...nodes.filter((entry) => entry.status === "online"),
    ...nodes.filter((entry) => entry.status !== "online"),
  ].slice(0, DASHBOARD_NODES);
  const read = node === undefined || shown.includes(node) ? shown : [...shown, node];
  const stats = useQueries({
    queries: read.map((entry) => ({
      queryKey: [...nodeKeys.detail(entry.id), "stats"] as const,
      queryFn: () =>
        unwrap(
          api.GET("/api/application/nodes/{node_id}/stats", {
            params: { path: { node_id: entry.id } },
          }),
        ),
      enabled: entry.status !== "pending_enrollment",
      refetchInterval: entry.status === "online" ? NODE_STATS_POLL_MS : false,
      retry: false,
    })),
  });
  const readings = read.map((entry, index) => {
    const result = stats[index];
    return {
      node: entry,
      samples: result?.data?.samples ?? [],
      loading: result?.isLoading === true,
      failed: result?.isError === true,
      retry: () => void result?.refetch(),
    };
  });
  const charted = node === undefined ? readings : readings.filter((entry) => entry.node === node);
  const referenceTime = Math.max(now, ...stats.map((result) => result.dataUpdatedAt));
  const usage = usageWindow(charted, referenceTime);
  const active = charted.some((entry) => entry.node.status === "online");
  const loading = list.loading || charted.some((entry) => entry.loading);
  return {
    list,
    node,
    shown,
    readings,
    charted,
    ...usage,
    now: referenceTime,
    active,
    loading,
    /** There is a curve to draw: samples of the last hour from a node that still reports. */
    hasHistory: usage.buckets.length > 0 && active,
  };
}

type DashboardNodes = ReturnType<typeof useDashboardNodes>;

function SampleAge({ at, now }: { at: number; now: number }) {
  const { i18n } = useLingui();
  const minutes = Math.max(0, Math.floor((now - at) / NODE_BUCKET_MS));
  const age = new Intl.RelativeTimeFormat(i18n.locale, { numeric: "auto", style: "short" });
  const stamp = new Date(at).toISOString();
  return (
    <time dateTime={stamp} title={formatDateTime(stamp, i18n.locale)}>
      {minutes < 60
        ? age.format(-minutes, "minute")
        : minutes < 1440
          ? age.format(-Math.floor(minutes / 60), "hour")
          : age.format(-Math.floor(minutes / 1440), "day")}
    </time>
  );
}

/** A reading against its base: "1.2 of 8 cores", with its share and age where no chart says them. */
function MetricBase({
  metric,
  reading,
  current,
  percent,
  now,
}: {
  metric: Metric;
  reading: Reading | undefined;
  current: boolean;
  /** Say the share too (no chart beside it). */
  percent: boolean;
  now: number;
}) {
  const { t, i18n } = useLingui();
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const label = metric === "cpu" ? t`CPU` : t`Memory`;
  if (reading === undefined) {
    return (
      <span data-usage-base={metric}>
        {label} · {t`No reading`}
      </span>
    );
  }
  const used = formatNumber(reading.used, i18n.locale, 1);
  const total = formatNumber(reading.total, i18n.locale);
  const share = usagePercent(reading);
  const base =
    metric === "cpu"
      ? reading.total === 1
        ? t`${used} of 1 core`
        : t`${used} of ${total} cores`
      : `${formatBytes(reading.used, i18n.locale, units)} / ${formatBytes(reading.total, i18n.locale, units)}`;
  return (
    <span className="min-w-0 break-words" data-usage-base={metric}>
      {label}{" "}
      {percent && (
        <strong className="font-semibold text-foreground">
          {formatPercent(share, i18n.locale, 0)}
        </strong>
      )}
      {percent && " · "}
      <span
        className={cn(
          "inline-flex items-baseline gap-1",
          current && usageLevel(share) === "near" && "font-medium text-warning",
          current && usageLevel(share) === "full" && "font-medium text-destructive",
        )}
      >
        {current && <UsageLevelIcon level={usageLevel(share)} />}
        {base}
      </span>
      {!current && (
        <>
          {" "}
          <Trans>
            (last reading <SampleAge at={reading.at} now={now} />)
          </Trans>
        </>
      )}
    </span>
  );
}

export function ResourceUsage({
  nodes,
  onSelect,
  className,
}: {
  nodes: DashboardNodes;
  onSelect: (id: string) => void;
  className?: string;
}) {
  const { t, i18n } = useLingui();
  const { list, node, charted, from, to, now, buckets, contributors, active, hasHistory } = nodes;
  const failed = charted.filter((entry) => entry.failed);
  const cpu = latestReading(buckets, "cpu");
  const chartMemory = latestReading(buckets, "memory");
  const stored = latestStoredMemory(charted.map((entry) => entry.node));
  // The node's stored report outlives the samples, which a panel restart clears.
  const memory =
    !hasHistory && stored !== undefined && (chartMemory === undefined || stored.at > chartMemory.at)
      ? stored
      : chartMemory;
  const isCurrent = (reading: Reading | undefined) =>
    active && reading !== undefined && now - reading.at <= STALE_AFTER_MS;
  const noChartReason =
    failed.length > 0 && active
      ? t`Resource usage could not be loaded.`
      : node?.status === "offline"
        ? t`The node is offline.`
        : node?.status === "pending_enrollment"
          ? t`Waiting for enrollment`
          : charted.length === 0
            ? t`No node yet`
            : !active
              ? list.nodes.length === 1
                ? t`The node is offline.`
                : t`No nodes are online.`
              : t`No samples in this range yet.`;
  const several = list.nodes.length > 1;
  const readingNodes = formatNumber(contributors.size, i18n.locale);
  const totalNodes = formatNumber(list.nodes.length, i18n.locale);
  const missing = charted
    .filter((entry) => !contributors.has(entry.node.id))
    .map((entry) => entry.node.name);
  const percent = (number: number) => formatPercent(number, i18n.locale, 0);
  const point = (at: number, reading: Reading | undefined) => ({
    at,
    value: reading === undefined ? Number.NaN : usagePercent(reading),
  });

  return (
    <DashboardPanel
      title={t`Resource usage`}
      note={
        <>
          {t`Last hour`}
          {several && node === undefined && !nodes.loading && (
            <span data-usage-coverage="">
              {" · "}
              {t`${readingNodes} of ${totalNodes} nodes`}
            </span>
          )}
        </>
      }
      action={
        several ? (
          <select
            aria-label={t`Node`}
            value={node?.id ?? ""}
            className={cn(
              selectClass,
              "h-8 w-auto max-w-[8.25rem] sm:max-w-52 bg-background text-[13px] text-ellipsis pointer-coarse:h-11",
            )}
            onChange={(event) => onSelect(event.currentTarget.value)}
          >
            <option value="">{t`All nodes`}</option>
            {list.nodes.map((entry) => (
              <option key={entry.id} value={entry.id}>
                {entry.name}
              </option>
            ))}
          </select>
        ) : undefined
      }
      className={className}
      fill
    >
      {list.failed ? (
        <LoadError
          compact
          title={t`The nodes could not be loaded`}
          error={list.error}
          onRetry={list.retry}
        />
      ) : nodes.loading && !hasHistory ? (
        <div aria-busy="true" data-usage-state="loading" className="flex flex-1 flex-col">
          <UsageSkeleton>
            <span role="status">
              {list.loading ? t`Loading the nodes…` : t`Loading resource usage…`}
            </span>
          </UsageSkeleton>
        </div>
      ) : (
        <div className="flex min-w-0 flex-1 flex-col gap-2">
          {hasHistory ? (
            <UsageHistoryChart
              key={node?.id ?? "all"}
              large
              fill
              label={t`CPU and memory usage, last hour`}
              from={from}
              to={to}
              intervalMs={NODE_BUCKET_MS}
              limit={100}
              format={percent}
              series={[
                {
                  key: "cpu",
                  label: t`CPU`,
                  metric: "cpu",
                  points: buckets.map((bucket) => point(bucket.at, bucket.cpu)),
                },
                {
                  key: "memory",
                  label: t`Memory`,
                  metric: "memory",
                  points: buckets.map((bucket) => point(bucket.at, bucket.memory)),
                },
              ]}
            />
          ) : (
            <p className="text-sm" data-usage-state="empty">
              {noChartReason}
            </p>
          )}
          {charted.length > 0 && (
            <p
              className={cn(
                "flex flex-wrap gap-x-5 gap-y-1 text-muted-foreground tabular-nums",
                hasHistory ? "text-xs" : "text-sm",
              )}
            >
              <MetricBase
                metric="cpu"
                reading={cpu}
                current={isCurrent(cpu)}
                percent={!hasHistory}
                now={now}
              />
              <MetricBase
                metric="memory"
                reading={memory}
                current={isCurrent(memory)}
                percent={!hasHistory}
                now={now}
              />
            </p>
          )}
          {several && hasHistory && missing.length > 0 && (
            <p className="text-xs break-words text-muted-foreground">
              {t`No usable samples: ${missing.join(", ")}`}
            </p>
          )}
          {failed.length > 0 && (
            <button
              type="button"
              className="min-h-6 self-start rounded-sm text-[13px] text-primary underline underline-offset-3 pointer-coarse:min-h-11"
              onClick={() => {
                for (const entry of failed) entry.retry();
              }}
            >
              {t`Retry failed readings`}
            </button>
          )}
        </div>
      )}
    </DashboardPanel>
  );
}

/** As high as the readout, the chart with its axis, and the line below that replace it. */
export function UsageSkeleton({ children }: { children?: ReactNode }) {
  return (
    <div className="flex flex-1 flex-col gap-2">
      {/* The readout, the plot's largest height and the axis: the ceiling of the loaded chart. */}
      <div className="flex max-h-[22rem] min-h-[182px] flex-1 flex-col gap-3 min-[581px]:min-h-[202px] min-[1650px]:min-h-[237px]">
        <Skeleton className="h-5 w-52 max-w-full shrink-0" />
        <Skeleton className="w-full flex-1" />
      </div>
      <p className="min-h-4 text-xs text-muted-foreground">{children}</p>
    </div>
  );
}

export function DashboardNodesTable({ nodes }: { nodes: DashboardNodes }) {
  const { t } = useLingui();
  const heading = useId();
  // Without a node the setup list and the usage panel already say so.
  if (
    !nodes.list.allowed ||
    (!nodes.list.loading && !nodes.list.failed && nodes.shown.length === 0)
  )
    return null;
  // One line: the table is the panel's only content, so its disclosure is the
  // head, with the way to the node page at the other end.
  return (
    <Card role="region" aria-labelledby={heading} className="relative min-w-0 py-2.5">
      <h2 id={heading} className="sr-only">{t`Nodes`}</h2>
      <CardContent className="min-w-0">
        {nodes.shown.length === 0 ? (
          <p className="flex min-h-8 items-center pr-32 text-sm text-muted-foreground">
            {nodes.list.failed ? t`The nodes could not be loaded` : t`Loading the nodes…`}
          </p>
        ) : (
          <details className="group min-w-0" data-widget="nodes">
            <summary className="inline-flex min-h-8 max-w-[calc(100%-6rem)] cursor-pointer list-none items-center gap-1.5 rounded-sm text-sm font-medium hover:text-primary pointer-coarse:-my-1.5 pointer-coarse:min-h-11 [&::-webkit-details-marker]:hidden">
              <ChevronRightIcon
                aria-hidden="true"
                className="size-4 shrink-0 transition-transform group-open:rotate-90 motion-reduce:transition-none"
              />
              <Trans>Show the nodes as a table</Trans>
            </summary>
            <div className="mt-2 min-w-0">
              <NodesTable nodes={nodes} />
            </div>
          </details>
        )}
        <div className="absolute top-2.5 right-(--card-inset) flex h-8 items-center">
          <WidgetLink to="/admin/nodes">
            <Trans>All nodes</Trans>
          </WidgetLink>
        </div>
      </CardContent>
    </Card>
  );
}

/** The nodes as a table: state, CPU, memory and daemon version, numbers right-aligned. */
export function NodesTable({ nodes }: { nodes: DashboardNodes }) {
  const { t, i18n } = useLingui();
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const { readings, shown, from, to, now } = nodes;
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
          {shown.map((node: Node) => {
            const reading = readings.find((entry) => entry.node.id === node.id);
            const { buckets } = usageBuckets(reading === undefined ? [] : [reading], from, to);
            const cpu = latestReading(buckets, "cpu");
            const memory = latestReading(buckets, "memory") ?? storedMemory(node);
            return (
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
                      {formatPercent(usagePercent(cpu), i18n.locale, 0)}
                      {(node.status !== "online" || now - cpu.at > STALE_AFTER_MS) && (
                        <SampleAge at={cpu.at} now={now} />
                      )}
                    </span>
                  ) : reading?.loading === true ? (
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
                    <>
                      {`${formatBytes(memory.used, i18n.locale, units)} / ${formatBytes(memory.total, i18n.locale, units)}`}
                      {(node.status !== "online" || now - memory.at > STALE_AFTER_MS) && (
                        <span className="ml-1">
                          <SampleAge at={memory.at} now={now} />
                        </span>
                      )}
                    </>
                  ) : reading?.loading === true ? (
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
            );
          })}
        </TableBody>
      </Table>
    </div>
  );
}
