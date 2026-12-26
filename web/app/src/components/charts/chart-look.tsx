// The Alpenglow drawing of a series, shared by the app's charts: a 2 px line in
// the metric's colour over a soft fill that fades to the baseline, dashed grid
// lines and a dot at the newest (or the pointed-at) sample. The charts stretch
// their viewBox to the available width, so every stroke is non-scaling and the
// dot is a round line cap. Classes and SVG attributes only (CSP).
import type { UsageMetric } from "@/components/ui/usage-meter";

interface SeriesLook {
  stroke: string;
  stop: string;
}

const LOOKS: Record<UsageMetric, SeriesLook> = {
  cpu: { stroke: "stroke-chart-1", stop: "[stop-color:var(--chart-1)]" },
  memory: { stroke: "stroke-chart-2", stop: "[stop-color:var(--chart-2)]" },
  disk: { stroke: "stroke-chart-3", stop: "[stop-color:var(--chart-3)]" },
};
const ORDER = [LOOKS.cpu, LOOKS.memory] as const;
/** The second series is dashed, the third dotted, so the lines differ without colour (WCAG 1.4.1). */
const SERIES_DASH = [undefined, "6 4", "1.5 4"] as const;

/** The dashes of a grid line. */
export const GRID_DASH = "3 4";

/** The colour of a series: its metric's, else by position (network: received, sent). */
export function seriesLook(index: number, metric?: UsageMetric | undefined): SeriesLook {
  return metric !== undefined ? LOOKS[metric] : (ORDER[index % ORDER.length] ?? LOOKS.cpu);
}

export function seriesDash(index: number): string | undefined {
  return SERIES_DASH[index % SERIES_DASH.length];
}

/** The fill under a series: its colour, fading out towards the baseline. */
export function SeriesGradient({
  id,
  index,
  metric,
}: {
  id: string;
  index: number;
  metric?: UsageMetric | undefined;
}) {
  const { stop } = seriesLook(index, metric);
  return (
    // In plot units, not per shape: runs of one series fade alike.
    <linearGradient id={id} x1="0" y1="0" x2="0" y2="1">
      <stop offset="0" className={stop} stopOpacity={0.27} />
      <stop offset="1" className={stop} stopOpacity={0.01} />
    </linearGradient>
  );
}

/** The dot on a sample. */
export function SeriesDot({
  x,
  y,
  index,
  metric,
}: {
  x: number;
  y: number;
  index: number;
  metric?: UsageMetric | undefined;
}) {
  return (
    <line
      x1={x}
      x2={x + 0.01}
      y1={y}
      y2={y}
      className={seriesLook(index, metric).stroke}
      strokeWidth={7}
      strokeLinecap="round"
      vectorEffect="non-scaling-stroke"
      data-series-dot=""
    />
  );
}

/** The sample of the line in a legend: the same colour and dashes. */
export function SeriesKey({ index, metric }: { index: number; metric?: UsageMetric | undefined }) {
  return (
    <svg viewBox="0 0 16 4" className="h-1 w-4 shrink-0" aria-hidden="true">
      <line
        x1={0}
        x2={16}
        y1={2}
        y2={2}
        className={seriesLook(index, metric).stroke}
        strokeWidth={3}
        strokeDasharray={seriesDash(index)}
      />
    </svg>
  );
}
