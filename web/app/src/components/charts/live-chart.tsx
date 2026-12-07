// SPEC-0014 D22, D57 (TASK-0137): one live chart, drawn as own SVG (no chart
// library). The picture is decorative for assistive technology: the text
// alternative is the visible list of the current value, minimum and maximum
// of every series. Only SVG attributes are set (no style attributes, which the
// CSP refuses); the lines fade in only without reduced motion.
import { Trans, useLingui } from "@lingui/react/macro";
import { useId } from "react";
import {
  CHART_HEIGHT,
  CHART_WIDTH,
  type ChartPoint,
  inWindow,
  niceTop,
  polylineRuns,
  summarize,
} from "@/components/charts/chart-model";
import { cn } from "@/lib/utils";

export interface ChartSeries {
  key: string;
  label: string;
  points: readonly ChartPoint[];
}

const SERIES_CLASSES = ["stroke-chart-1", "stroke-chart-2"] as const;
/** The second series is dashed too, so the lines differ without color (WCAG 1.4.1). */
const SERIES_DASH = [undefined, "6 4"] as const;

export function LiveChart({
  id,
  title,
  series,
  end,
  windowMs,
  format,
  max,
  stale = false,
}: {
  /** A stable name for tests and the legend (`data-chart`). */
  id: string;
  title: string;
  series: readonly ChartSeries[];
  /** The right edge of the window (the newest sample time). */
  end: number;
  windowMs: number;
  format: (value: number) => string;
  /** A fixed top of the value axis (e.g. the memory limit); else from the data. */
  max?: number | undefined;
  /** No new samples arrive (connection lost or a failed refresh): the newest value is "last". */
  stale?: boolean;
}) {
  const { t, i18n } = useLingui();
  const titleId = useId();
  const minutes = Math.round(windowMs / 60_000);
  const span = new Intl.NumberFormat(i18n.locale, {
    style: "unit",
    unit: "minute",
    unitDisplay: "long",
  }).format(minutes);
  // D57: the picture, the axis and the text alternative all cover the same window.
  const visible = series.map((item) => ({ ...item, points: inWindow(item.points, end, windowMs) }));
  const highest = Math.max(
    0,
    ...visible.flatMap((item) => item.points.map((point) => point.value)),
  );
  const top = max !== undefined && max > 0 ? Math.max(max, highest) : niceTop(highest);
  const empty = visible.every((item) => item.points.length === 0);

  return (
    <figure
      data-chart={id}
      aria-labelledby={titleId}
      className="flex min-w-0 flex-col gap-2 rounded-xl border bg-subtle p-3.5"
    >
      <figcaption id={titleId} className="flex flex-wrap items-baseline justify-between gap-x-2">
        <span className="text-sm font-medium">{title}</span>
        <span className="text-xs text-muted-foreground">{t`Last ${span}`}</span>
      </figcaption>
      <svg
        viewBox={`0 0 ${CHART_WIDTH} ${CHART_HEIGHT}`}
        preserveAspectRatio="none"
        className="h-20 w-full overflow-visible"
        aria-hidden="true"
        focusable="false"
      >
        {[0.25, 0.5, 0.75].map((fraction) => (
          <line
            key={fraction}
            x1={0}
            x2={CHART_WIDTH}
            y1={CHART_HEIGHT * fraction}
            y2={CHART_HEIGHT * fraction}
            className="stroke-border"
            strokeWidth={1}
            vectorEffect="non-scaling-stroke"
          />
        ))}
        <line
          x1={0}
          x2={CHART_WIDTH}
          y1={CHART_HEIGHT}
          y2={CHART_HEIGHT}
          className="stroke-muted-foreground"
          strokeWidth={1}
          vectorEffect="non-scaling-stroke"
        />
        {visible.flatMap((item, index) =>
          polylineRuns(item.points, end, windowMs, top).map((points, run) => (
            <polyline
              // rv0137 L7: the run's position, not its coordinates, so a line
              // that moves with every sample keeps its element (no re-fade).
              // biome-ignore lint/suspicious/noArrayIndexKey: runs are ordered by time and only move.
              key={`${item.key}:${run}`}
              data-series={item.key}
              data-run={run}
              points={points}
              fill="none"
              className={cn(
                SERIES_CLASSES[index % SERIES_CLASSES.length],
                "motion-safe:animate-in motion-safe:fade-in motion-safe:duration-300",
              )}
              strokeWidth={2}
              strokeLinejoin="round"
              strokeLinecap="round"
              strokeDasharray={SERIES_DASH[index % SERIES_DASH.length]}
              vectorEffect="non-scaling-stroke"
            />
          )),
        )}
      </svg>
      {empty ? (
        <p className="text-sm text-muted-foreground">
          <Trans>Waiting for the first sample…</Trans>
        </p>
      ) : (
        <dl className="flex flex-col gap-1 text-sm" data-chart-summary={id}>
          {visible.map((item, index) => {
            const summary = summarize(item.points);
            const now = summary !== undefined ? format(summary.current) : "";
            const min = summary !== undefined ? format(summary.min) : "";
            const most = summary !== undefined ? format(summary.max) : "";
            return (
              <div key={item.key} className="flex flex-wrap items-baseline gap-x-3 gap-y-0.5">
                <dt className="flex items-center gap-1.5 font-medium">
                  <svg viewBox="0 0 16 4" className="h-1 w-4 shrink-0" aria-hidden="true">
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
                  {item.label}
                </dt>
                <dd className="tabular-nums">
                  {summary === undefined ? (
                    <Trans>no sample yet</Trans>
                  ) : stale ? (
                    t`last ${now} (no new samples), min ${min}, max ${most}`
                  ) : (
                    t`now ${now}, min ${min}, max ${most}`
                  )}
                </dd>
              </div>
            );
          })}
        </dl>
      )}
    </figure>
  );
}
