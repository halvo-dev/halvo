// TASK-0342: the usage history of one resource, the chart of the usage meter
// family (components/ui/usage-meter.tsx, docs/design/patterns.md "Usage
// meter"). One or two series (network: received solid, sent dashed) over a
// fixed time range [from, to), scaled to the limit where there is one (dashed
// line), else to a "nice" top; values above the limit raise the axis to the
// real maximum and the limit line moves down to its value. Missing minutes
// stay gaps: the line breaks, a faint band marks them and a note counts them.
// Times are in the account's time zone (lib/format.ts).
// A readout above the plot shows the newest values; hovering or the arrow keys
// move a cursor and the readout follows it (polite live region). SVG
// attributes only (CSP); no animation.
import { useLingui } from "@lingui/react/macro";
import {
  type KeyboardEvent,
  type PointerEvent,
  useId,
  useState,
  useSyncExternalStore,
} from "react";
import { niceTop } from "@/components/charts/chart-model";
import { getDisplayTimeZone, subscribeDisplayTimeZone } from "@/lib/format";
import { cn } from "@/lib/utils";

export interface HistoryPoint {
  at: number;
  value: number;
  /** The line breaks before this point (a missing interval or a counter reset). */
  breakBefore?: boolean | undefined;
}

export interface HistoryChartSeries {
  key: string;
  label: string;
  /** Points sorted by time. */
  points: readonly HistoryPoint[];
}

const WIDTH = 300;
const HEIGHT = 80;
const SERIES_CLASSES = ["stroke-chart-1", "stroke-chart-2"] as const;
/** The second series is dashed too, so the lines differ without colour (WCAG 1.4.1). */
const SERIES_DASH = [undefined, "6 4"] as const;

interface Gap {
  from: number;
  to: number;
}

/**
 * The intervals of [from, to) without a point (bins of `intervalMs` from
 * `from`), merged into spans, and how many there are. Leading and trailing
 * missing intervals count too; an interval with any point is not missing.
 */
export function missingIntervals(
  points: readonly { at: number }[],
  from: number,
  to: number,
  intervalMs: number,
): { spans: Gap[]; count: number } {
  const bins = Math.max(0, Math.ceil((to - from) / intervalMs));
  const seen = new Uint8Array(bins);
  for (const point of points) {
    const bin = Math.floor((point.at - from) / intervalMs);
    if (bin >= 0 && bin < bins) seen[bin] = 1;
  }
  const spans: Gap[] = [];
  let count = 0;
  for (let bin = 0; bin < bins; bin++) {
    if (seen[bin] === 1) continue;
    count += 1;
    const start = from + bin * intervalMs;
    const end = Math.min(to, start + intervalMs);
    const last = spans[spans.length - 1];
    if (last !== undefined && last.to === start) last.to = end;
    else spans.push({ from: start, to: end });
  }
  return { spans, count };
}

/** The runs of a series: a new run after an explicit break or more than 1.5 intervals. */
function runsOf(points: readonly HistoryPoint[], intervalMs: number): HistoryPoint[][] {
  const runs: HistoryPoint[][] = [];
  let run: HistoryPoint[] = [];
  for (const point of points) {
    const previous = run[run.length - 1];
    if (
      previous !== undefined &&
      (point.breakBefore === true || point.at - previous.at > intervalMs * 1.5)
    ) {
      runs.push(run);
      run = [];
    }
    run.push(point);
  }
  if (run.length > 0) runs.push(run);
  return runs;
}

/** The point of a sorted series nearest to `at`, if one lies within one interval. */
function nearest(
  points: readonly { at: number; value: number }[],
  at: number,
  intervalMs: number,
): { at: number; value: number } | undefined {
  let low = 0;
  let high = points.length - 1;
  while (low < high) {
    const middle = (low + high) >> 1;
    if ((points[middle]?.at ?? 0) < at) low = middle + 1;
    else high = middle;
  }
  const candidates = [points[low - 1], points[low]].filter(
    (point): point is { at: number; value: number } => point !== undefined,
  );
  let best: { at: number; value: number } | undefined;
  for (const point of candidates) {
    if (best === undefined || Math.abs(point.at - at) < Math.abs(best.at - at)) best = point;
  }
  return best !== undefined && Math.abs(best.at - at) <= intervalMs ? best : undefined;
}

export function UsageHistoryChart({
  series,
  from,
  to,
  intervalMs,
  limit,
  format,
  label,
  className,
}: {
  series: readonly HistoryChartSeries[];
  /** The range [from, to), as epoch milliseconds. */
  from: number;
  to: number;
  /** The spacing of the stored samples; longer spans without a point are gaps. */
  intervalMs: number;
  /** The limit the axis is scaled to; undefined = no limit. */
  limit?: number | undefined;
  format: (value: number) => string;
  /** What the chart shows, e.g. "CPU, last 6 hours" (names the keyboard stop). */
  label: string;
  className?: string;
}) {
  const { t, i18n } = useLingui();
  const readoutId = useId();
  const [cursor, setCursor] = useState<number | undefined>(undefined);
  // SPEC-0013 D16: the account's zone, also when it changes while the page is open.
  const timeZone = useSyncExternalStore(subscribeDisplayTimeZone, getDisplayTimeZone);
  const span = Math.max(1, to - from);
  const values = series
    .flatMap((item) => item.points.map((point) => point.value))
    .filter((value) => Number.isFinite(value));
  const highest = Math.max(0, ...values);
  const hasLimit = limit !== undefined && Number.isFinite(limit) && limit > 0;
  // Scaled to the limit; values above it raise the axis to their maximum.
  const top = hasLimit ? Math.max(limit, highest) : niceTop(highest);
  const overLimit = hasLimit && highest > limit;
  const x = (at: number) => ((at - from) / span) * WIDTH;
  const y = (value: number) => HEIGHT - (Math.max(0, value) / top) * HEIGHT;
  const timeFormat = new Intl.DateTimeFormat(i18n.locale, {
    hour: "2-digit",
    minute: "2-digit",
    ...(timeZone !== undefined ? { timeZone } : {}),
  });
  const primary = series[0]?.points ?? [];
  const empty = series.every((item) => item.points.length === 0);
  const missing = empty ? { spans: [], count: 0 } : missingIntervals(primary, from, to, intervalMs);
  const missingMinutes = Math.round((missing.count * intervalMs) / 60_000);
  const gaps = missing.spans;

  // The cursor snaps to the stored or live point nearest to it (primary series).
  const at = cursor ?? primary[primary.length - 1]?.at;
  const readout =
    at === undefined
      ? undefined
      : series.map((item) => ({
          key: item.key,
          label: item.label,
          point: nearest(item.points, at, intervalMs),
        }));

  const move = (next: number | undefined) => {
    if (next === undefined) return setCursor(undefined);
    const point = nearest(primary, next, span);
    setCursor(point?.at);
  };
  const onPointer = (event: PointerEvent<SVGSVGElement>) => {
    const box = event.currentTarget.getBoundingClientRect();
    if (box.width <= 0) return;
    move(from + ((event.clientX - box.left) / box.width) * span);
  };
  const onKey = (event: KeyboardEvent<SVGSVGElement>) => {
    if (primary.length === 0) return;
    const index = primary.findIndex((point) => point.at === at);
    const current = index === -1 ? primary.length - 1 : index;
    let next: number | undefined;
    if (event.key === "ArrowLeft") next = Math.max(0, current - 1);
    else if (event.key === "ArrowRight") next = Math.min(primary.length - 1, current + 1);
    else if (event.key === "Home") next = 0;
    else if (event.key === "End") next = primary.length - 1;
    else if (event.key === "Escape") {
      setCursor(undefined);
      return;
    } else return;
    event.preventDefault();
    setCursor(primary[next]?.at);
  };

  return (
    <figure className={cn("flex min-w-0 flex-col gap-1.5", className)} data-usage-history="">
      <p
        id={readoutId}
        className="flex min-h-5 flex-wrap items-center gap-x-3 text-xs text-muted-foreground tabular-nums"
        aria-live="polite"
        data-history-readout=""
      >
        {readout !== undefined && at !== undefined ? (
          <>
            <time dateTime={new Date(at).toISOString()}>
              {/* "now" only while the newest value is current, else its time. */}
              {cursor === undefined && to - at <= intervalMs * 1.5 ? t`now` : timeFormat.format(at)}
            </time>
            {readout.map((item, index) => (
              <span key={item.key} className="inline-flex items-center gap-1.5">
                {series.length > 1 && <SeriesKey index={index} />}
                {series.length > 1 && <span>{item.label}</span>}
                <span className="font-semibold text-foreground">
                  {item.point !== undefined && Number.isFinite(item.point.value)
                    ? format(item.point.value)
                    : t`no sample`}
                </span>
              </span>
            ))}
          </>
        ) : (
          <span>{t`No samples in this range yet.`}</span>
        )}
      </p>
      <div className="relative">
        <svg
          viewBox={`0 0 ${WIDTH} ${HEIGHT}`}
          preserveAspectRatio="none"
          role="img"
          aria-label={label}
          aria-describedby={readoutId}
          // A keyboard stop only when there is something to move through.
          tabIndex={empty ? undefined : 0}
          onPointerMove={onPointer}
          onPointerLeave={() => setCursor(undefined)}
          onKeyDown={onKey}
          onBlur={() => setCursor(undefined)}
          className="block h-20 w-full touch-pan-y overflow-visible rounded-sm focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring"
        >
          {gaps.map((gap) => (
            <rect
              key={`${gap.from}:${gap.to}`}
              x={x(Math.max(from, gap.from))}
              y={0}
              width={Math.max(0.5, x(gap.to) - x(Math.max(from, gap.from)))}
              height={HEIGHT}
              className="fill-muted"
              data-history-gap=""
            />
          ))}
          <line
            x1={0}
            x2={WIDTH}
            y1={HEIGHT / 2}
            y2={HEIGHT / 2}
            className="stroke-border"
            strokeWidth={1}
            vectorEffect="non-scaling-stroke"
          />
          <line
            x1={0}
            x2={WIDTH}
            y1={0}
            y2={0}
            className={hasLimit && !overLimit ? "stroke-border-strong" : "stroke-border"}
            strokeWidth={1}
            strokeDasharray={hasLimit && !overLimit ? "4 3" : undefined}
            vectorEffect="non-scaling-stroke"
          />
          {overLimit && (
            // The limit inside the raised axis: values above it are over the limit.
            <line
              x1={0}
              x2={WIDTH}
              y1={y(limit)}
              y2={y(limit)}
              className="stroke-danger-solid"
              strokeWidth={1}
              strokeDasharray="4 3"
              vectorEffect="non-scaling-stroke"
              data-history-limit=""
            />
          )}
          <line
            x1={0}
            x2={WIDTH}
            y1={HEIGHT}
            y2={HEIGHT}
            className="stroke-border-strong"
            strokeWidth={1}
            vectorEffect="non-scaling-stroke"
          />
          {series.flatMap((item, index) =>
            runsOf(
              item.points.filter((point) => Number.isFinite(point.value)),
              intervalMs,
            ).map((run) =>
              run.length === 1 ? (
                // A lone sample between gaps is a short mark, not an invisible line.
                <line
                  key={`${item.key}:${run[0]?.at}`}
                  x1={x(run[0]?.at ?? 0) - 0.6}
                  x2={x(run[0]?.at ?? 0) + 0.6}
                  y1={y(run[0]?.value ?? 0)}
                  y2={y(run[0]?.value ?? 0)}
                  className={SERIES_CLASSES[index % SERIES_CLASSES.length]}
                  strokeWidth={2}
                  strokeLinecap="round"
                  vectorEffect="non-scaling-stroke"
                />
              ) : (
                <polyline
                  key={`${item.key}:${run[0]?.at}`}
                  data-series={item.key}
                  points={run.map((point) => `${x(point.at)},${y(point.value)}`).join(" ")}
                  fill="none"
                  className={SERIES_CLASSES[index % SERIES_CLASSES.length]}
                  strokeWidth={1.5}
                  strokeLinejoin="round"
                  strokeLinecap="round"
                  strokeDasharray={SERIES_DASH[index % SERIES_DASH.length]}
                  vectorEffect="non-scaling-stroke"
                />
              ),
            ),
          )}
          {cursor !== undefined && (
            <line
              x1={x(cursor)}
              x2={x(cursor)}
              y1={0}
              y2={HEIGHT}
              className="stroke-muted-foreground"
              strokeWidth={1}
              vectorEffect="non-scaling-stroke"
              data-history-cursor=""
            />
          )}
        </svg>
      </div>
      <figcaption className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-0.5 text-xs text-muted-foreground tabular-nums">
        <span>{timeFormat.format(from)}</span>
        <span data-history-scale="">
          {hasLimit
            ? overLimit
              ? t`Limit ${format(limit)} (dashed) · top ${format(top)}`
              : t`Limit ${format(limit)}`
            : t`Top ${format(top)}`}
        </span>
        <span>{t`now`}</span>
      </figcaption>
      {missingMinutes > 0 && (
        <p className="text-xs text-muted-foreground" data-history-gaps="">
          {t`Shaded: no samples for ${missingMinutes} min.`}
        </p>
      )}
    </figure>
  );
}

function SeriesKey({ index }: { index: number }) {
  return (
    <svg viewBox="0 0 16 4" className="h-1 w-3 shrink-0" aria-hidden="true">
      <line
        x1={0}
        x2={16}
        y1={2}
        y2={2}
        className={SERIES_CLASSES[index % SERIES_CLASSES.length]}
        strokeWidth={3}
        strokeDasharray={SERIES_DASH[index % SERIES_DASH.length]}
      />
    </svg>
  );
}
