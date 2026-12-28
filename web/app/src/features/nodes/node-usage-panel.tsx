// The usage panel of the node page (TASK-0640 Q2): CPU, memory and data disk,
// each with its value, its limit and its curve of the last hour in percent of
// that limit, over one time axis. The panel's samples live in memory
// (GET …/nodes/{node_id}/stats); without them the meters show the node's last
// report and a line says why there is no curve. Load, swap and the single disks
// stand under the curves (node-host-usage.tsx).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useSyncExternalStore } from "react";
import { clockFormat } from "@/components/charts/chart-model";
import {
  type HistoryPoint,
  missingIntervals,
  UsageHistoryChart,
} from "@/components/charts/usage-history-chart";
import { InfoPopover } from "@/components/ui/info-popover";
import { Skeleton } from "@/components/ui/skeleton";
import { UsageLevelIcon, type UsageMetric, usageLevel } from "@/components/ui/usage-meter";
import { DashboardPanel } from "@/features/admin-dashboard/dashboard-panel";
import { hasReading, meterColumns, NodeMeters, nodeStatsQuery } from "@/features/nodes/node-card";
import { NodeHostUsage } from "@/features/nodes/node-host-usage";
import {
  HISTORY_INTERVAL_MS,
  type NodeHistory,
  nodeHistory,
  type Range,
  type Usage,
  usagePercent,
} from "@/features/nodes/node-usage";
import { formatNumber, formatPercent } from "@/features/resources/resource-model";
import { isApiError, type Node } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import {
  formatBytes,
  formatBytesOf,
  formatDateTime,
  getDisplayTimeZone,
  getUnitSystem,
  subscribeDisplayTimeZone,
  subscribeUnitSystem,
} from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

export function NodeUsagePanel({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.nodes.read", { nodeId: node.id });
  const query = useQuery({
    ...nodeStatsQuery(node),
    // An offline node too: the panel may still hold samples of the hour.
    enabled: allowed && node.status !== "pending_enrollment",
  });
  // The last answer, also a failed one: samples nobody refreshes grow old.
  const asked = Math.max(query.dataUpdatedAt, query.errorUpdatedAt);
  const history = nodeHistory(node, query.data?.samples ?? [], asked);
  const drawn = history.latest !== undefined;

  let body: ReactNode;
  if (query.isLoading) {
    body = (
      <div aria-busy="true" className="flex min-w-0 flex-col gap-3">
        <p role="status" className="sr-only">
          {t`Loading the node's usage…`}
        </p>
        <Skeleton className="h-20 w-full" />
        <Skeleton className="h-20 w-full" />
        <Skeleton className="h-20 w-full" />
      </div>
    );
  } else if (drawn) {
    body = (
      <>
        {query.isError && (
          <p role="status" className="text-sm text-muted-foreground" data-stats-refresh-failed="">
            {t`The usage could not be refreshed; the charts show the last samples.`}
          </p>
        )}
        <UsageRows history={history} />
        {query.data !== undefined && (
          <NodeHostUsage
            node={node}
            stats={query.data}
            current={history.current}
            className="border-t pt-4"
          />
        )}
      </>
    );
  } else {
    const failed = query.isError && !isApiError(query.error, "not_implemented");
    body = (
      <>
        {hasReading(node) && (
          <NodeMeters
            node={node}
            stats={{ data: undefined, isLoading: false }}
            className={meterColumns}
          />
        )}
        {allowed && (
          <p
            role={failed ? "alert" : undefined}
            className={cn("text-sm", failed ? "text-destructive" : "text-muted-foreground")}
            data-usage-history-state={failed ? "failed" : "empty"}
          >
            {failed
              ? failureText(i18n, query.error, t`The node's usage could not be loaded.`)
              : query.isError
                ? t`This panel keeps no usage history.`
                : t`No samples yet. They start when the node reports and after a panel restart.`}
          </p>
        )}
      </>
    );
  }

  return (
    <DashboardPanel
      title={t`Usage`}
      note={drawn ? t`Last hour` : undefined}
      action={
        <InfoPopover label={t`About the live usage`}>
          <Trans>
            The panel keeps the node's samples of the last hour in memory; they start again after a
            panel restart.
          </Trans>
        </InfoPopover>
      }
    >
      <div className="@container flex min-w-0 flex-col gap-4" data-node-usage="">
        {body}
        <p className="flex min-w-0 flex-wrap gap-x-5 gap-y-1 border-t pt-3 text-[13px] text-muted-foreground tabular-nums">
          <span>
            {node.daemon_version !== null
              ? t`Daemon ${node.daemon_version}`
              : t`Daemon version unknown`}
          </span>
          <span>
            {node.last_seen_at !== null
              ? t`Last report ${formatDateTime(node.last_seen_at, i18n.locale)}`
              : t`Never connected`}
          </span>
        </p>
      </div>
    </DashboardPanel>
  );
}

/** Not a zero: a minute without the value breaks the line. */
function shareOf(usage: Usage | undefined): number {
  return usage === undefined ? Number.NaN : usagePercent(usage);
}

function cpuShare(cpu: number, cpus: number): number {
  return cpus === 0 ? Number.NaN : Math.min(100, (cpu / cpus) * 100);
}

/** The times under the plots: every 20 minutes of the hour. */
const TICKS = [0, 20, 40, 60] as const;
const LAST_TICK = 60;

/**
 * One row per metric: its value against the limit in its own unit ("1.4 of 8
 * cores", "10 GiB / 16 GiB") and in percent, with the least and the most of the
 * hour, and its curve in percent of that limit. Three plots over one time axis
 * and not three lines in one plot: a node often has all three near the same
 * share, where the lines cover each other.
 */
function UsageRows({ history }: { history: NodeHistory }) {
  const { t, i18n } = useLingui();
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const { minutes, latest, cpus } = history;
  const bytes = (value: number) => formatBytes(value, i18n.locale, units);
  const cores = (value: number) => formatNumber(value, i18n.locale, 1);
  const usage = (value: Usage | undefined) =>
    value === undefined ? undefined : formatBytesOf(value.used, value.total, i18n.locale, units);
  const used = cores(latest?.cpu ?? 0);
  const total = formatNumber(cpus, i18n.locale);
  // One sample per minute: the count is the minutes.
  const missingMinutes = missingIntervals(
    minutes,
    history.from,
    history.to,
    HISTORY_INTERVAL_MS,
  ).count;
  return (
    <div className="flex min-w-0 flex-col gap-1.5">
      <div className="flex min-w-0 flex-col gap-4">
        <UsageRow
          metric="cpu"
          term={t`CPU`}
          chartLabel={t`CPU usage, last hour`}
          reading={
            latest === undefined
              ? undefined
              : cpus === 0
                ? t`${used} cores`
                : cpus === 1
                  ? t`${used} of 1 core`
                  : t`${used} of ${total} cores`
          }
          share={latest === undefined ? Number.NaN : cpuShare(latest.cpu, cpus)}
          points={minutes.map(({ at, cpu }) => ({ at, value: cpuShare(cpu, cpus) }))}
          history={history}
          range={history.cpu}
          format={cores}
        />
        <UsageRow
          metric="memory"
          term={t`Memory`}
          chartLabel={t`Memory usage, last hour`}
          reading={usage(latest?.memory)}
          share={shareOf(latest?.memory)}
          points={minutes.map(({ at, memory }) => ({ at, value: shareOf(memory) }))}
          history={history}
          range={history.memory}
          format={bytes}
        />
        <UsageRow
          metric="disk"
          term={t`Data disk`}
          chartLabel={t`Data disk usage, last hour`}
          reading={usage(latest?.disk)}
          share={shareOf(latest?.disk)}
          points={minutes.map(({ at, disk }) => ({ at, value: shareOf(disk) }))}
          history={history}
          range={history.disk}
          format={bytes}
        />
      </div>
      <TimeAxis from={history.from} to={history.to} />
      {missingMinutes > 0 && (
        <p className="text-xs text-muted-foreground" data-history-gaps="">
          {t`Shaded: no samples for ${missingMinutes} min.`}
        </p>
      )}
    </div>
  );
}

/** The value beside its curve; below 42 rem above it. */
const rowColumns = "@2xl:grid-cols-[16.5rem_minmax(0,1fr)]";
/** The width of "100 %" beside the plots. */
const scaleColumn = "w-10 shrink-0 text-end";

/** The one time axis of the three plots. Decorative: each curve says its times itself. */
function TimeAxis({ from, to }: { from: number; to: number }) {
  const { t, i18n } = useLingui();
  const timeZone = useSyncExternalStore(subscribeDisplayTimeZone, getDisplayTimeZone);
  const clock = clockFormat(i18n.locale, timeZone);
  return (
    <div
      aria-hidden="true"
      className={cn("grid min-w-0 gap-x-6 text-xs text-muted-foreground tabular-nums", rowColumns)}
      data-usage-times=""
    >
      <div className="flex min-w-0 gap-2.5 @2xl:col-start-2">
        <span className={scaleColumn} />
        <div className="flex min-w-0 flex-1 justify-between">
          {TICKS.map((tick) => (
            <span key={tick}>
              {tick === LAST_TICK ? t`now` : clock.format(from + ((to - from) * tick) / LAST_TICK)}
            </span>
          ))}
        </div>
      </div>
    </div>
  );
}

/**
 * The chart's own readout. At rest it would repeat the value at the left, so only
 * screen readers get it. With a cursor (pointer or arrow keys) it shows the value
 * of that minute: over the plot, or in the free end of the name's line when the
 * plot stands under the value. It takes no room, so nothing moves.
 */
const readoutOnCursor =
  "[&_[data-history-readout]]:absolute [&_[data-history-readout]]:top-0 [&_[data-history-readout]]:end-0 @2xl:[&_[data-history-readout]]:top-auto @2xl:[&_[data-history-readout]]:bottom-full [&:not(:has([data-history-cursor]))_[data-history-readout]]:sr-only";
/** Without a single value "no sample" stands where the curve would be. */
const readoutInPlot =
  "relative [&_[data-history-readout]]:absolute [&_[data-history-readout]]:inset-x-0 [&_[data-history-readout]]:bottom-4 [&_[data-history-readout]]:justify-center [&_[data-history-readout]>span]:bg-card [&_[data-history-readout]>span]:px-2";

function UsageRow({
  metric,
  term,
  chartLabel,
  reading,
  share,
  points,
  history,
  range,
  format,
}: {
  metric: UsageMetric;
  term: string;
  chartLabel: string;
  /** The value against the limit in its own unit, undefined when unknown. */
  reading: string | undefined;
  /** 0-100, NaN when unknown. */
  share: number;
  points: readonly HistoryPoint[];
  history: NodeHistory;
  range: Range | undefined;
  format: (value: number) => string;
}) {
  const { t, i18n } = useLingui();
  // Only a current value can be near its limit now.
  const level = history.current ? usageLevel(share) : "ok";
  const percent = (part: number) => formatPercent(part, i18n.locale, 0);
  const least = range === undefined ? "" : format(range.min);
  const most = range === undefined ? "" : format(range.max);
  return (
    <div
      className={cn("relative grid min-w-0 gap-x-6 gap-y-3", rowColumns)}
      data-usage={metric}
      data-level={level}
    >
      <dl className="flex min-w-0 flex-col self-end">
        <dt className="text-[13px] leading-5 text-muted-foreground">{term}</dt>
        <dd
          className={cn(
            "inline-flex min-w-0 items-center gap-1.5 font-semibold break-words tabular-nums",
            reading === undefined && "font-normal text-muted-foreground",
            level === "near" && "text-warning-foreground",
            level === "full" && "text-destructive",
          )}
        >
          <UsageLevelIcon level={level} />
          <span className="min-w-0">
            {reading ?? t`No data`}
            {reading !== undefined && Number.isFinite(share) && (
              <span className="font-normal whitespace-nowrap text-muted-foreground">
                {" · "}
                {percent(share)}
              </span>
            )}
          </span>
        </dd>
        {range !== undefined && (
          <dd className="text-xs text-muted-foreground tabular-nums">
            {t`${least} to ${most} in the last hour`}
          </dd>
        )}
      </dl>
      <div className="flex min-w-0 items-end gap-2.5 @2xl:relative">
        {/* As high as the plot; half a line over it puts each number on its line. */}
        <span
          aria-hidden="true"
          className={cn(
            "-my-1.5 flex h-[4.25rem] flex-col justify-between text-xs leading-3 text-muted-foreground tabular-nums",
            scaleColumn,
          )}
        >
          <span>{percent(100)}</span>
          <span>{percent(0)}</span>
        </span>
        {/* The time axis, the scale and the note on gaps are the panel's, once for all plots. */}
        <UsageHistoryChart
          className={cn(
            "flex-1 [&_[data-history-gaps]]:hidden [&_figcaption]:hidden [&_svg]:h-14",
            points.some((point) => Number.isFinite(point.value)) ? readoutOnCursor : readoutInPlot,
          )}
          label={chartLabel}
          from={history.from}
          to={history.to}
          intervalMs={HISTORY_INTERVAL_MS}
          limit={100}
          format={percent}
          series={[{ key: metric, label: term, metric, points }]}
        />
      </div>
    </div>
  );
}
