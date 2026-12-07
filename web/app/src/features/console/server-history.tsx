// TASK-0342 (Jonas, 2026-12-03: "auch die Vergangenheit sehen"): under the
// live meters, ONE chart of the stored usage (one sample per minute for 24 h,
// TASK-0343) with a metric switch (CPU / Memory / Network) and a range switch
// (1 h / 6 h / 24 h). The live samples of this page continue the line at the
// right edge. Both switches are the app's filter chips (patterns.md "Filter
// chips"); the chart is the usage meter family's (patterns.md "Usage meter").
import { useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useId, useState, useSyncExternalStore } from "react";
import { UsageHistoryChart } from "@/components/charts/usage-history-chart";
import { LoadError } from "@/components/load-error";
import { FilterChip, FilterChipGroup } from "@/components/ui/filter-chips";
import { Skeleton } from "@/components/ui/skeleton";
import {
  HISTORY_RANGES,
  type HistoryMetric,
  type HistoryRange,
  historySeries,
  RANGE_MS,
  resourceHistoryQueryOptions,
} from "@/features/console/resource-history";
import type { StatsSample } from "@/features/console/use-console";
import { formatPercent } from "@/features/resources/resource-model";
import { formatByteRate, formatBytes, getUnitSystem, subscribeUnitSystem } from "@/lib/format";

const METRICS: readonly HistoryMetric[] = ["cpu", "memory", "network"];

export function ServerUsageHistory({
  serverId,
  samples,
}: {
  serverId: string;
  /** This page's live samples; they continue the stored line at the right edge. */
  samples: readonly StatsSample[];
}) {
  const { t, i18n } = useLingui();
  const [metric, setMetric] = useState<HistoryMetric>("cpu");
  const [range, setRange] = useState<HistoryRange>("1h");
  const query = useQuery(resourceHistoryQueryOptions(serverId, range));
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const headingId = useId();

  const metricName: Record<HistoryMetric, string> = {
    cpu: t`CPU`,
    memory: t`Memory`,
    network: t`Network`,
  };
  const rangeName: Record<HistoryRange, string> = { "1h": t`1 h`, "6h": t`6 h`, "24h": t`24 h` };
  const rangeLong: Record<HistoryRange, string> = {
    "1h": t`last hour`,
    "6h": t`last 6 hours`,
    "24h": t`last 24 hours`,
  };

  let body: ReactNode;
  if (query.isPending) {
    body = (
      <div className="flex flex-col gap-1.5" data-history-loading="">
        <span className="sr-only">{t`Loading the usage history…`}</span>
        <Skeleton className="h-5 w-40" />
        <Skeleton className="h-20 w-full" />
      </div>
    );
  } else if (query.isError) {
    body = (
      <LoadError
        compact
        title={t`The usage history could not be loaded.`}
        error={query.error}
        onRetry={() => query.refetch()}
        data-history-error=""
      />
    );
  } else {
    const history = query.data;
    const series = historySeries(history, samples, metric);
    const lastLive = samples[samples.length - 1]?.at ?? 0;
    const to = Math.max(Date.parse(history.to) || Date.now(), lastLive);
    const from = to - RANGE_MS[range];
    const inRange = series.map((points) => points.filter((point) => point.at >= from));
    const format =
      metric === "cpu"
        ? (value: number) => formatPercent(value, i18n.locale, value < 10 ? 1 : 0)
        : metric === "memory"
          ? (value: number) => formatBytes(value, i18n.locale, units)
          : (value: number) => formatByteRate(value, i18n.locale, units);
    // The history's limits are authoritative: null is unlimited (TASK-0343).
    const limit =
      metric === "cpu"
        ? positive(history.limits.cpu_percent)
        : metric === "memory"
          ? positive(history.limits.memory_bytes)
          : undefined;
    body = (
      <UsageHistoryChart
        series={
          metric === "network"
            ? [
                { key: "rx", label: t`Received`, points: inRange[0] ?? [] },
                { key: "tx", label: t`Sent`, points: inRange[1] ?? [] },
              ]
            : [{ key: metric, label: metricName[metric], points: inRange[0] ?? [] }]
        }
        from={from}
        to={to}
        intervalMs={Math.max(1, history.interval_seconds) * 1000}
        limit={limit}
        format={format}
        label={`${metricName[metric]}, ${rangeLong[range]}`}
      />
    );
  }

  return (
    <section
      aria-labelledby={headingId}
      className="flex min-w-0 flex-col gap-2 pt-2"
      data-usage-history-block=""
    >
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5">
        {/* TASK-0433: the disclosure's summary names it visibly ("History (24 h)"). */}
        <h3 id={headingId} className="sr-only">
          {t`History`}
        </h3>
        <FilterChipGroup label={t`Time range`}>
          {HISTORY_RANGES.map((item) => (
            <FilterChip key={item} pressed={range === item} onClick={() => setRange(item)}>
              {rangeName[item]}
            </FilterChip>
          ))}
        </FilterChipGroup>
      </div>
      <FilterChipGroup label={t`Metric`}>
        {METRICS.map((item) => (
          <FilterChip key={item} pressed={metric === item} onClick={() => setMetric(item)}>
            {metricName[item]}
          </FilterChip>
        ))}
      </FilterChipGroup>
      {body}
    </section>
  );
}

function positive(value: number | null | undefined): number | undefined {
  return value !== null && value !== undefined && value > 0 ? value : undefined;
}
