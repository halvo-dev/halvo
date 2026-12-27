// SPEC-0014 D22, D57 (TASK-0137, P-UI-02): the live usage of one server, fed
// by the console WebSocket's `stats` frames (every second while attached, every
// 10 s from an older node) over the account's graph period. There is no history: the buffer starts empty on
// every page load. Every reading has a text alternative.
//
// Alpenglow: the compact resource tiles read the console's stats ring. The
// persisted 24-hour series is fetched only after its disclosure is opened.
import { Trans, useLingui } from "@lingui/react/macro";
import {
  ActivityIcon,
  ArrowDownIcon,
  ArrowUpIcon,
  CpuIcon,
  HardDriveIcon,
  MemoryStickIcon,
} from "lucide-react";
import { type ReactNode, useId, useState, useSyncExternalStore } from "react";
import { type ChartPoint, inWindow, summarize } from "@/components/charts/chart-model";
import { UsageDash, UsageMeter, type UsageValue } from "@/components/ui/usage-meter";
import { liveRates } from "@/features/console/live-rates";
import { ServerUsageHistory } from "@/features/console/server-history";
import { OverviewDisclosure } from "@/features/console/server-overview-connect";
import type { StatsSample } from "@/features/console/use-console";
import { formatPercent, share } from "@/features/resources/resource-model";
import type { ServerResources } from "@/lib/api";
import {
  formatByteRate,
  formatBytes,
  formatDateTime,
  getUnitSystem,
  subscribeUnitSystem,
} from "@/lib/format";
import { cn } from "@/lib/utils";

export function ServerMeters({
  samples,
  windowMs,
  stale: staleProp,
  fallback,
  cpuLimitPercent,
  diskLimitBytes,
  unavailable,
  historyServerId,
  className,
}: {
  samples: readonly StatsSample[];
  windowMs: number;
  /** The console is not connected: the newest values are the last ones, not current. */
  stale?: boolean;
  /** The panel's last resource sample, shown until the first live frame arrives. */
  fallback?: ServerResources | null | undefined;
  /** The server's CPU limit in percent (100 % = one core); undefined = no limit. */
  cpuLimitPercent?: number | undefined;
  diskLimitBytes?: number | undefined;
  unavailable?: "forbidden" | "node_offline" | "pending" | "offline" | undefined;
  /** The server whose stored history the chart under the meters shows; undefined = no chart. */
  historyServerId?: string | undefined;
  className?: string;
}) {
  const { t, i18n } = useLingui();
  // No parameter defaults: React Compiler 1.0 skips a function with them.
  const stale = staleProp ?? false;
  const headingId = useId();
  // Sizes follow the unit system in force (SPEC-0014 D40), also when it changes later.
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const bytes = (value: number) => formatBytes(value, i18n.locale, units);
  const rate = (value: number) => formatByteRate(value, i18n.locale, units);
  const percent = (value: number) => formatPercent(value, i18n.locale, value < 10 ? 1 : 0);
  const last = samples[samples.length - 1];
  const end = last?.at ?? Date.now();
  const live = last !== undefined;
  const fromPanel = !live && fallback !== null && fallback !== undefined ? fallback : undefined;
  // Only a frame of the open console of a server that is up is live. The panel's
  // last sample and the last frame before a stop or an outage are shown quietly.
  const dim = !live || stale || unavailable !== undefined;
  const span = new Intl.NumberFormat(i18n.locale, {
    style: "unit",
    unit: "minute",
    unitDisplay: "long",
  }).format(Math.round(windowMs / 60_000));

  const clip = (points: ChartPoint[]) => inWindow(points, end, windowMs);
  const memoryLimit =
    last !== undefined && last.memory_max_bytes > 0
      ? last.memory_max_bytes
      : fromPanel !== undefined && fromPanel.memory_limit_bytes > 0
        ? fromPanel.memory_limit_bytes
        : undefined;
  const diskLimit =
    fallback !== null && fallback !== undefined && fallback.disk_quota_bytes > 0
      ? fallback.disk_quota_bytes
      : diskLimitBytes !== undefined && diskLimitBytes > 0
        ? diskLimitBytes
        : undefined;
  const cpuLimit =
    cpuLimitPercent !== undefined && cpuLimitPercent > 0 ? cpuLimitPercent : undefined;

  /** A reading: the live series' newest value and peak, else the panel's last sample. */
  const reading = (
    points: readonly ChartPoint[],
    panelValue: number | null | undefined,
    limit: number | undefined,
    format: (value: number) => string,
  ): UsageValue | undefined => {
    // Non-finite samples (a broken frame) are skipped, never drawn or printed.
    const summary = summarize(points.filter((point) => Number.isFinite(point.value)));
    const current = summary?.current ?? (fromPanel !== undefined ? panelValue : undefined);
    // A non-finite number is no reading (a dash), never "NaN".
    if (current === undefined || current === null || !Number.isFinite(current)) return undefined;
    return {
      // Stale values are dimmed and the note above says why; no "last" prefix
      // that would wrap the row.
      value: format(current),
      limit: limit !== undefined ? `/ ${format(limit)}` : t`no limit`,
      share: limit !== undefined ? share(current, limit) : undefined,
      peak: limit !== undefined && summary !== undefined ? share(summary.max, limit) : undefined,
      peakText: summary !== undefined && points.length > 1 ? format(summary.max) : undefined,
    };
  };

  const cpu = reading(
    clip(samples.map((sample) => ({ at: sample.at, value: sample.cpu_usage_permille / 10 }))),
    fromPanel?.cpu_usage_percent,
    cpuLimit,
    percent,
  );
  const memory = reading(
    clip(samples.map((sample) => ({ at: sample.at, value: sample.memory_current_bytes }))),
    fromPanel?.memory_bytes,
    memoryLimit,
    bytes,
  );
  const disk = reading(
    clip(
      samples
        .filter((sample) => sample.disk_state !== "unknown")
        .map((sample) => ({ at: sample.at, value: sample.disk_used_bytes })),
    ),
    fromPanel?.disk_used_bytes,
    diskLimit,
    bytes,
  );
  const rates = liveRates(samples);

  let note: ReactNode;
  if (fromPanel !== undefined) {
    const at = formatDateTime(fromPanel.sampled_at, i18n.locale);
    note = <Trans>No live values yet. Shown: the panel's last sample from {at}.</Trans>;
  } else if (last !== undefined && stale) {
    const at = formatDateTime(last.sampled_at, i18n.locale);
    note = <Trans>No new samples: the console is not connected. Last sample: {at}.</Trans>;
  } else if (last !== undefined && unavailable === "offline") {
    const at = formatDateTime(last.sampled_at, i18n.locale);
    note = <Trans>No new samples: the server is not running. Last sample: {at}.</Trans>;
  } else if (!live) {
    switch (unavailable) {
      case "forbidden":
        note = <Trans>You do not have permission to read live usage.</Trans>;
        break;
      case "node_offline":
        note = <Trans>No live values while the node is offline.</Trans>;
        break;
      case "pending":
        note = <Trans>Live usage is available after setup.</Trans>;
        break;
      case "offline":
        note = <Trans>No current values: the server is not running.</Trans>;
        break;
      default:
        note = <Trans>Waiting for the first sample…</Trans>;
    }
  }
  const tile =
    "grid grid-cols-1 content-start gap-y-1 rounded-xl border bg-panel px-3 py-2.5 sm:px-4 md:px-5 md:py-3";
  // On the narrowest phones a long value and its limit take two lines: every value
  // has the room for both, so a longer one does not push the page down.
  const value =
    "[&>dd]:col-span-1 [&>dd]:text-start [&>dd>span]:whitespace-normal @max-[21rem]:[&>[data-usage-value]]:min-h-10";
  const term = "inline-flex min-w-0 items-center gap-1.5 text-xs sm:text-sm";
  const icon = "hidden size-4 shrink-0 sm:block";
  return (
    <section
      aria-labelledby={headingId}
      // The tiles go by the page's own width: beside the sidebar a tablet has no
      // room for four of them.
      className={cn("@container flex min-w-0 flex-col gap-1.5", className)}
      data-live-charts=""
    >
      <h2 id={headingId} className="sr-only">
        <Trans>Live usage</Trans>
      </h2>
      <dl className="grid min-w-0 grid-cols-2 gap-2 md:gap-4 @2xl:grid-cols-4">
        <UsageMeter
          id="cpu"
          metric="cpu"
          term={
            <span className={term}>
              <CpuIcon aria-hidden="true" className={icon} />
              {t`CPU`}
            </span>
          }
          usage={cpu}
          dim={dim}
          className={cn(tile, value)}
        />
        <UsageMeter
          id="memory"
          metric="memory"
          term={
            <span className={term}>
              <MemoryStickIcon aria-hidden="true" className={icon} />
              {t`Memory`}
            </span>
          }
          usage={memory}
          dim={dim}
          className={cn(tile, value)}
        />
        <UsageMeter
          id="disk"
          metric="disk"
          term={
            <span className={term}>
              <HardDriveIcon aria-hidden="true" className={icon} />
              {t`Disk`}
            </span>
          }
          usage={disk}
          dim={dim}
          className={cn(tile, value)}
        />
        <div className={tile} data-usage="network">
          <dt className="min-w-0 truncate text-sm text-muted-foreground">
            <span className={term}>
              <ActivityIcon aria-hidden="true" className={icon} />
              {t`Network`}
            </span>
          </dt>
          {/* Columns by the longest rate, not by the current one: a new value
              never moves the other or changes the height of the tile. Four tiles
              beside each other are often too narrow for both: then the two lines
              are set close, so the console below stays above the fold. */}
          <dd className="grid min-w-0 grid-cols-[repeat(auto-fit,minmax(min(100%,6.75rem),1fr))] gap-x-3 gap-y-0.5 text-sm tabular-nums @min-[42rem]:@max-[70.5rem]:gap-y-0 @min-[42rem]:@max-[70.5rem]:leading-4">
            <Rate
              id="rx"
              label={t`Received`}
              value={rates.rx}
              format={rate}
              stale={dim}
              icon={<ArrowDownIcon aria-hidden="true" className="size-3.5 shrink-0" />}
            />
            <Rate
              id="tx"
              label={t`Sent`}
              value={rates.tx}
              format={rate}
              stale={dim}
              icon={<ArrowUpIcon aria-hidden="true" className="size-3.5 shrink-0" />}
            />
          </dd>
        </div>
      </dl>
      <p className="sr-only">{live ? t`Last ${span}` : ""}</p>
      {/* One line under the tiles: the history's disclosure, and at its end the
          disk's rates or why the values are missing or old. An open history
          takes the full width and that part moves above it. */}
      <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-4 gap-y-1 [&>details[open]]:basis-full [&:has(>details[open])>:not(details)]:order-first">
        {historyServerId !== undefined ? (
          // TASK-0433 (AC-01, density rule 5): the stored history with its range
          // and metric chips waits behind one disclosure and loads when first opened.
          <LazyDisclosure summary={<Trans>History (24 h)</Trans>}>
            <ServerUsageHistory serverId={historyServerId} samples={samples} />
            <AboutValues />
          </LazyDisclosure>
        ) : (
          /* TASK-0303 (density rule 5): help read once sits behind a disclosure. */
          <OverviewDisclosure summary={<Trans>About these values</Trans>}>
            <AboutValues />
          </OverviewDisclosure>
        )}
        {note !== undefined ? (
          <p className="text-xs text-muted-foreground" data-meters-note="">
            {note}
          </p>
        ) : (
          // An older node sends no such counters: then there is nothing to show.
          rates.disk !== undefined && (
            <DiskRates read={rates.disk.read} write={rates.disk.write} format={rate} />
          )
        )}
      </div>
    </section>
  );
}

function AboutValues() {
  return (
    <p className="max-w-[70ch] pt-2 text-xs text-muted-foreground">
      <Trans>
        The meters show the samples of this page: up to one per second, or one every 10 seconds from
        a node with an older version. The chart shows one sample per minute for the last 24 hours;
        shaded spans had no sample. CPU: 100 % is one core.
      </Trans>
    </p>
  );
}

/** A disclosure whose content mounts when it is first opened (and then stays). */
function LazyDisclosure({ summary, children }: { summary: ReactNode; children: ReactNode }) {
  const [opened, setOpened] = useState(false);
  return (
    <OverviewDisclosure
      summary={summary}
      data-usage-history-disclosure=""
      onToggle={(open) => {
        if (open) setOpened(true);
      }}
    >
      {opened ? children : null}
    </OverviewDisclosure>
  );
}

/**
 * TASK-0590: what the server reads from and writes to the disk of its node.
 * Each number keeps the room of the longest one, so the line never moves.
 */
function DiskRates({
  read,
  write,
  format,
}: {
  read: number | undefined;
  write: number | undefined;
  format: (value: number) => string;
}) {
  const { t } = useLingui();
  const rates = [
    { id: "read", label: t`Read`, value: read },
    { id: "write", label: t`Written`, value: write },
  ];
  return (
    <div
      className="flex min-w-0 flex-wrap items-baseline gap-x-3 text-xs text-muted-foreground"
      data-usage="block-io"
    >
      <span>{t`Disk access`}</span>
      <dl className="flex min-w-0 flex-wrap gap-x-3 tabular-nums">
        {rates.map(({ id, label, value }) => (
          <div key={id} className="flex gap-1.5" data-rate={id}>
            <dt>{label}</dt>
            <dd className="min-w-[5.25rem] font-semibold text-foreground">
              {value === undefined ? <UsageDash /> : format(value)}
            </dd>
          </div>
        ))}
      </dl>
    </div>
  );
}

/** One network rate: an arrow, the rate, and its name for screen readers. */
function Rate({
  id,
  label,
  value,
  format,
  stale,
  icon,
}: {
  /** rx or tx, for tests (`data-rate`). */
  id: string;
  label: string;
  value: number | undefined;
  format: (value: number) => string;
  stale: boolean;
  icon: ReactNode;
}) {
  return (
    <span className="inline-flex items-center gap-1 whitespace-nowrap tabular-nums" data-rate={id}>
      <span className="text-muted-foreground">{icon}</span>
      <span className="sr-only">{label}</span>
      {value === undefined || !Number.isFinite(value) ? (
        <UsageDash />
      ) : (
        <span className={cn("font-semibold", stale && "text-muted-foreground")}>
          {format(value)}
        </span>
      )}
    </span>
  );
}
