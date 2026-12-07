// TASK-0342: the one usage meter of the app (docs/design/patterns.md "Usage
// meter"). A reading against its limit reads as "value / limit" in tabular
// figures with a thin bar under it: neutral below 85 %, amber from 85 %, red
// from 95 % with a warning icon (and the words for screen readers), "no limit"
// and no bar without a limit, an optional tick at the period's peak. In a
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

const FILL: Record<UsageLevel, string> = {
  ok: "fill-foreground/55",
  near: "fill-warning-solid",
  full: "fill-danger-solid",
};

/**
 * The bar alone (0–100 of the limit). Without a share it is the bare track,
 * which list cells use to keep their rows even. Decorative.
 */
export function UsageBar({
  share,
  peak,
  dim,
  className,
}: {
  share: number | undefined;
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
    <svg
      viewBox="0 0 100 6"
      preserveAspectRatio="none"
      aria-hidden="true"
      focusable="false"
      data-meter={value === undefined ? "none" : Math.round(value)}
      data-level={level}
      className={cn("block h-1.5 w-full overflow-hidden rounded-full", className)}
    >
      <rect x={0} y={0} width={100} height={6} className="fill-track" />
      {value !== undefined && (
        <rect
          x={0}
          y={0}
          width={width}
          height={6}
          className={dim === true ? "fill-foreground/25" : FILL[level]}
        />
      )}
      {tick !== undefined && tick - width > 1.5 && (
        <rect
          x={Math.max(0, tick - 0.6)}
          y={0}
          width={1.2}
          height={6}
          className="fill-muted-foreground"
          data-meter-peak=""
        />
      )}
    </svg>
  );
}

/** Amber or red readings: a warning icon, and the state in words for screen readers. */
export function UsageLevelIcon({ level }: { level: UsageLevel }) {
  if (level === "ok") return null;
  return (
    <>
      <TriangleAlertIcon
        aria-hidden="true"
        className={cn(
          "-my-0.5 size-3.5 shrink-0",
          level === "full" ? "text-destructive" : "text-warning-foreground",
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
  return (
    <span
      className={cn("inline-flex items-center gap-1.5 whitespace-nowrap tabular-nums", className)}
    >
      <UsageLevelIcon level={usageLevel(finiteShare(usage.share))} />
      <span>
        <span className={cn("font-semibold", dim === true && "text-muted-foreground")}>
          {usage.value}
        </span>
        {usage.limit !== undefined && (
          <span className="text-muted-foreground"> {usage.limit}</span>
        )}
        {usage.peakText !== undefined && (
          <span className="sr-only">
            {", "}
            <Trans>peak {usage.peakText}</Trans>
          </span>
        )}
      </span>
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
  dim,
  empty,
  className,
  id,
}: {
  term: ReactNode;
  usage: UsageValue | undefined;
  dim?: boolean | undefined;
  /** What stands in for the value without one (default: a dash, "No data"). */
  empty?: ReactNode | undefined;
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
        "grid min-w-0 grid-cols-[minmax(0,auto)_minmax(0,1fr)] items-baseline gap-x-3 gap-y-1.5",
        className,
      )}
      data-usage={id}
    >
      <dt id={termId} className="min-w-0 truncate text-sm text-muted-foreground">
        {term}
      </dt>
      <dd className="min-w-0 text-right text-sm" data-usage-value={id}>
        <UsageText usage={usage} dim={dim} empty={empty} />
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
            <UsageBar share={share} peak={usage?.peak} dim={dim} />
          </>
        ) : usage?.limit === undefined ? (
          <UsageBar share={undefined} />
        ) : (
          // A reading without a limit has no scale: no track that would claim one.
          <span aria-hidden="true" className="block h-1.5" />
        )}
      </dd>
    </div>
  );
}
