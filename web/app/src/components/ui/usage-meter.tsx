// TASK-0342: the one usage meter of the app (docs/design/patterns.md "Usage
// meter"). A reading against its limit reads as "value / limit" in tabular
// figures with a thin bar under it. Alpenglow: the bar carries the colour of its
// `metric` (CPU warm, memory blue, disk green; neutral without one) below 85 %
// of the limit, amber from 85 %, red from 95 %. Amber and red also colour the
// value and add a warning triangle and the words for screen readers. "no
// limit" and no bar without a limit, an optional tick at the period's peak. In a
// `UsageMeter` row a visually hidden native `<meter>` (name, value 0–100, the
// reading as value text) speaks for the bar; alone (`UsageBar`, table cells) it is decorative next to its
// text. Non-finite numbers count as "no value". SVG attributes only, no
// inline styles (CSP).
import { Trans, useLingui } from "@lingui/react/macro";
import { TriangleAlertIcon } from "lucide-react";
import { type ReactNode, useId } from "react";
import { cn } from "@/lib/utils";

/** From this share of the limit on, a meter turns amber. */
export const USAGE_NEAR = 85;
/** From this share on, it turns red. */
export const USAGE_FULL = 95;

/** What a meter measures; it picks the bar's colour, the same as in the charts. */
export type UsageMetric = "cpu" | "memory" | "disk";

export type UsageLevel = "ok" | "near" | "full";

/** A share that can be drawn: finite, else undefined. */
export function finiteShare(share: number | undefined): number | undefined {
  return share !== undefined && Number.isFinite(share) ? share : undefined;
}

export function usageLevel(share: number | undefined): UsageLevel {
  if (share === undefined || !Number.isFinite(share)) return "ok";
  if (share >= USAGE_FULL) return "full";
  if (share >= USAGE_NEAR) return "near";
  return "ok";
}

/** One reading: the value, the limit suffix ("/ 8 GiB" or "no limit") and its share (0–100). */
export interface UsageValue {
  /** The measured value, e.g. "5 GiB" or "46 %". */
  value: string;
  /** The muted text after the value: "/ 8 GiB", or "no limit"; undefined to say nothing. */
  limit: string | undefined;
  /** 0–100 against the limit, or undefined when there is no limit to measure against. */
  share: number | undefined;
  /** The period's peak as a share of the limit (live readings only). */
  peak?: number | undefined;
  /** The peak as text for screen readers, e.g. "5.9 GiB". */
  peakText?: string | undefined;
}

const METRIC_FILL: Record<UsageMetric, string> = {
  cpu: "fill-chart-1",
  memory: "fill-chart-2",
  disk: "fill-chart-3",
};

const VALUE_TEXT: Record<UsageLevel, string | undefined> = {
  ok: undefined,
  near: "text-warning-foreground",
  full: "text-destructive",
};

function fillClass(level: UsageLevel, metric: UsageMetric | undefined): string {
  if (level === "full") return "fill-danger-solid";
  if (level === "near") return "fill-warning-solid";
  return metric === undefined ? "fill-foreground/55" : METRIC_FILL[metric];
}

/**
 * The bar alone (0–100 of the limit), decorative. Draw it only with a share: a
 * bare track reads as "0 %".
 */
export function UsageBar({
  share,
  metric,
  peak,
  dim,
  className,
}: {
  share: number | undefined;
  metric?: UsageMetric | undefined;
  /** A tick at the period's peak (0–100), drawn when it is clearly above the value. */
  peak?: number | undefined;
  /** No new values (the console is not connected): the bar turns quiet. */
  dim?: boolean | undefined;
  className?: string;
}) {
  const value = finiteShare(share);
  const level = usageLevel(value);
  const width = value === undefined ? 0 : Math.min(100, Math.max(value > 0 ? 2 : 0, value));
  const peakValue = finiteShare(peak);
  const tick =
    peakValue !== undefined && value !== undefined ? Math.min(100, Math.max(0, peakValue)) : undefined;
  return (
    // No viewBox: percentages keep the ends round at every width.
    <svg
      aria-hidden="true"
      focusable="false"
      data-meter={value === undefined ? "none" : Math.round(value)}
      data-level={level}
      data-metric={metric}
      className={cn("block h-[5px] w-full overflow-hidden rounded-full rtl:-scale-x-100", className)}
    >
      <rect width="100%" height="100%" className="fill-track" />
      {value !== undefined && (
        <rect
          width={`${width}%`}
          height="100%"
          rx={2.5}
          className={dim === true ? "fill-foreground/25" : fillClass(level, metric)}
        />
      )}
      {tick !== undefined && tick - width > 1.5 && (
        <rect
          x={`${Math.max(0, tick - 0.6)}%`}
          width="1.2%"
          height="100%"
          className="fill-muted-foreground"
          data-meter-peak=""
        />
      )}
    </svg>
  );
}

/**
 * Amber or red readings: a warning icon, and the state in words for screen
 * readers. It sits in the line of text and never moves the text's baseline or
 * the height of the line; the caller sets the space after it.
 */
export function UsageLevelIcon({ level, dim }: { level: UsageLevel; dim?: boolean | undefined }) {
  if (level === "ok") return null;
  return (
    <>
      <TriangleAlertIcon
        aria-hidden="true"
        className={cn(
          "-my-0.5 inline-block size-3.5 shrink-0 align-[-0.125em]",
          // An old reading keeps its sign, not its alarm colour.
          dim === true ? "text-muted-foreground" : VALUE_TEXT[level],
        )}
      />
      <span className="sr-only">
        {level === "full" ? <Trans>at the limit</Trans> : <Trans>near the limit</Trans>}
      </span>
    </>
  );
}

/** "5 GiB / 8 GiB" with the warning icon in front; `empty` (a dash by default) without a value. */
export function UsageText({
  usage,
  dim,
  empty,
  className,
}: {
  usage: UsageValue | undefined;
  dim?: boolean | undefined;
  empty?: ReactNode | undefined;
  className?: string;
}) {
  if (usage === undefined) return <>{empty ?? <UsageDash />}</>;
  const level = usageLevel(finiteShare(usage.share));
  return (
    // Plain inline text: a flex box would take the icon's edge as its baseline
    // and lift the value above a limit that stands beside it.
    // The number stays before its unit in right-to-left text too.
    <span dir="ltr" className={cn("whitespace-nowrap tabular-nums", className)}>
      <span
        className={cn(
          "font-medium whitespace-nowrap [&>svg]:me-1.5",
          dim === true ? "text-muted-foreground" : VALUE_TEXT[level],
        )}
      >
        <UsageLevelIcon level={level} dim={dim} />
        {usage.value}
      </span>
      {usage.limit !== undefined && (
        <span className="text-[0.93em] text-muted-foreground"> {usage.limit}</span>
      )}
      {usage.peakText !== undefined && (
        <span className="sr-only">
          {", "}
          <Trans>peak {usage.peakText}</Trans>
        </span>
      )}
    </span>
  );
}

/** A dash with a spoken label, for a reading without a value. */
export function UsageDash({ label }: { label?: string }) {
  const { t } = useLingui();
  return (
    <span className="text-faint-foreground">
      <span aria-hidden="true">—</span>
      <span className="sr-only">{label ?? t`No data`}</span>
    </span>
  );
}

/**
 * One meter row inside a `<dl>`: the name on the left, the value / limit on
 * the right, the bar under both. Rows of one list share their height.
 */
export function UsageMeter({
  term,
  usage,
  metric,
  dim,
  empty,
  loading,
  className,
  id,
}: {
  term: ReactNode;
  usage: UsageValue | undefined;
  metric?: UsageMetric | undefined;
  dim?: boolean | undefined;
  /** What stands in for the value without one (default: a dash, "No data"). */
  empty?: ReactNode | undefined;
  /** The first reading is on its way (`empty` is its skeleton): the track stands in for the bar. */
  loading?: boolean | undefined;
  className?: string;
  /** A stable name for tests (`data-usage`). */
  id?: string;
}) {
  const { t } = useLingui();
  const termId = useId();
  const share = finiteShare(usage?.share);
  const level = usageLevel(share);
  const levelText =
    level === "full" ? t`at the limit` : level === "near" ? t`near the limit` : undefined;
  const valueText =
    usage === undefined
      ? undefined
      : [`${usage.value}${usage.limit !== undefined ? ` ${usage.limit}` : ""}`, levelText]
          .filter((part) => part !== undefined)
          .join(", ");
  return (
    <div
      className={cn(
        "grid min-w-0 grid-cols-[minmax(0,auto)_minmax(min-content,1fr)] items-baseline gap-x-3 gap-y-1.5",
        className,
      )}
      data-usage={id}
    >
      <dt id={termId} className="min-w-0 truncate text-sm text-muted-foreground">
        {term}
      </dt>
      <dd className="min-w-0 text-end text-sm" data-usage-value={id}>
        <UsageText usage={usage} dim={dim} empty={empty} className="whitespace-normal" />
      </dd>
      <dd className="col-span-2">
        {share !== undefined ? (
          // A reading against a limit: a native meter (name, 0–100, the reading
          // in words) for assistive technology; the drawn bar stays decorative.
          <>
            <meter
              className="sr-only"
              aria-labelledby={termId}
              min={0}
              max={100}
              value={Math.round(Math.min(100, Math.max(0, share)))}
              aria-valuetext={valueText}
            />
            <UsageBar share={share} metric={metric} peak={usage?.peak} dim={dim} />
          </>
        ) : loading === true ? (
          <UsageBar share={undefined} />
        ) : (
          // No reading, or no limit to measure it against: an empty track would
          // look like zero. The row keeps its height.
          <span aria-hidden="true" className="block h-[5px]" />
        )}
      </dd>
    </div>
  );
}
