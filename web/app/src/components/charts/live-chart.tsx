// SPEC-0014 D22, D57 (TASK-0137): one live chart, drawn as own SVG (no chart
// library). The picture is decorative for assistive technology: the text
// alternative is the visible list of the current value, minimum and maximum
// of every series. Only SVG attributes are set (no style attributes, which the
// CSP refuses); the lines fade in only without reduced motion.
import { Trans, useLingui } from "@lingui/react/macro";
import { useId } from "react";
import {
  GRID_DASH,
  SeriesDot,
  SeriesGradient,
  SeriesKey,
  seriesDash,
  seriesLook,
} from "@/components/charts/chart-look";
import {
  CHART_HEIGHT,
  CHART_WIDTH,
  type ChartPoint,
  inWindow,
  niceTop,
  polylineRuns,
  summarize,
} from "@/components/charts/chart-model";
import type { UsageMetric } from "@/components/ui/usage-meter";
import { cn } from "@/lib/utils";

export interface ChartSeries {
  key: string;
  label: string;
  points: readonly ChartPoint[];
  /** Picks the colour of a server reading; without it the position does. */
  metric?: UsageMetric | undefined;
}

/** A run's points closed along the baseline. */
function areaUnder(points: string): string {
  const list = points.split(" ");
  const first = list[0]?.split(",")[0];
  const last = list.at(-1)?.split(",")[0];
  return `${first},${CHART_HEIGHT} ${points} ${last},${CHART_HEIGHT}`;
}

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
      className="flex min-w-0 flex-col gap-2 rounded-xl border bg-card p-4"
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
        <defs>
          {visible.map((item, index) => (
            <SeriesGradient
              key={item.key}
              id={`${titleId}-fill-${index}`}
              index={index}
              metric={item.metric}
            />
          ))}
        </defs>
        {[0, 0.25, 0.5, 0.75, 1].map((fraction) => (
          <line
            key={fraction}
            x1={0}
            x2={CHART_WIDTH}
            y1={CHART_HEIGHT * fraction}
            y2={CHART_HEIGHT * fraction}
            className="stroke-border"
            strokeWidth={1}
            strokeDasharray={GRID_DASH}
            vectorEffect="non-scaling-stroke"
          />
        ))}
        {visible.flatMap((item, index) =>
          polylineRuns(item.points, end, windowMs, top).map((points, run) => (
            <polygon
              // biome-ignore lint/suspicious/noArrayIndexKey: runs are ordered by time and only move.
              key={`${item.key}:${run}`}
              points={areaUnder(points)}
              fill={`url(#${titleId}-fill-${index})`}
              data-area={item.key}
            />
          )),
        )}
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
                seriesLook(index, item.metric).stroke,
                "motion-safe:animate-in motion-safe:fade-in motion-safe:duration-300",
              )}
              strokeWidth={2}
              strokeLinejoin="round"
              strokeLinecap="round"
              strokeDasharray={seriesDash(index)}
              vectorEffect="non-scaling-stroke"
            />
          )),
        )}
        {visible.map((item, index) => {
          const last = polylineRuns(item.points, end, windowMs, top).at(-1)?.split(" ").at(-1);
          const [x, y] = (last ?? "").split(",").map(Number);
          return x === undefined || y === undefined ? null : (
            <SeriesDot key={item.key} x={x} y={y} index={index} metric={item.metric} />
          );
        })}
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
                  <SeriesKey index={index} metric={item.metric} />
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
