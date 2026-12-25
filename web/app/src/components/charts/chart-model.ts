// SPEC-0014 D22, D57 (TASK-0137): the data side of the live charts. The
// browser keeps the samples of the user's graph period in memory (no history,
// no storage); the charts are own SVG components (no chart library).

/** One value at one time (milliseconds since the epoch). */
export interface ChartPoint {
  at: number;
  value: number;
  /** The line does not join this point to the one before (a counter reset). */
  gapBefore?: boolean;
}

/** The daemon samples every 10 s (SPEC-0004 D15); a longer gap breaks the line. */
export const SAMPLE_INTERVAL_MS = 10_000;
export const MAX_GAP_MS = 2.5 * SAMPLE_INTERVAL_MS;

/** The chart window: the user's `graph_period_minutes`, clamped to 1–60 (SPEC-0009 D25). */
export function periodMs(minutes: number): number {
  const clamped = Number.isFinite(minutes) ? Math.min(60, Math.max(1, Math.round(minutes))) : 10;
  return clamped * 60_000;
}

/**
 * Appends `sample` to a ring buffer ordered by time and drops what is older
 * than `windowMs` before the newest sample. A sample at or before the last
 * one (a resend after a reconnect) replaces nothing and is ignored.
 */
export function appendSample<T extends { at: number }>(
  buffer: readonly T[],
  sample: T,
  windowMs: number,
): T[] {
  const last = buffer[buffer.length - 1];
  if (last !== undefined && sample.at <= last.at) return buffer as T[];
  const start = sample.at - windowMs;
  const kept = buffer.filter((item) => item.at >= start);
  kept.push(sample);
  return kept;
}

/** Keeps only the samples inside the window ending at the newest one (a shorter period). */
export function trimToWindow<T extends { at: number }>(
  buffer: readonly T[],
  windowMs: number,
): T[] {
  const last = buffer[buffer.length - 1];
  if (last === undefined) return [];
  return buffer.filter((item) => item.at >= last.at - windowMs);
}

/**
 * Bytes per second from cumulative counters (network rx/tx since the
 * container's start). A counter that went down (a restarted container) starts
 * a new run: that pair gives no rate.
 */
export function counterRates(points: readonly ChartPoint[]): ChartPoint[] {
  const rates: ChartPoint[] = [];
  let reset = false;
  for (let index = 1; index < points.length; index += 1) {
    const previous = points[index - 1];
    const current = points[index];
    if (previous === undefined || current === undefined) continue;
    const seconds = (current.at - previous.at) / 1000;
    const delta = current.value - previous.value;
    if (seconds <= 0 || delta < 0) {
      reset = true;
      continue;
    }
    rates.push(
      reset
        ? { at: current.at, value: delta / seconds, gapBefore: true }
        : { at: current.at, value: delta / seconds },
    );
    reset = false;
  }
  return rates;
}

/** The points inside the window `[end - windowMs, end]` (the user's graph period, D57). */
export function inWindow(
  points: readonly ChartPoint[],
  end: number,
  windowMs: number,
): ChartPoint[] {
  return points.filter((point) => point.at >= end - windowMs && point.at <= end);
}

export interface SeriesSummary {
  current: number;
  min: number;
  max: number;
}

/** The text alternative of a series: its newest value, minimum and maximum. */
export function summarize(points: readonly ChartPoint[]): SeriesSummary | undefined {
  const last = points[points.length - 1];
  if (last === undefined) return undefined;
  let min = last.value;
  let max = last.value;
  for (const point of points) {
    if (point.value < min) min = point.value;
    if (point.value > max) max = point.value;
  }
  return { current: last.value, min, max };
}

export const CHART_WIDTH = 300;
export const CHART_HEIGHT = 80;

/**
 * The `points` attribute of an SVG polyline over the window
 * `[end - windowMs, end]` and the value range `[0, top]`, in the chart's
 * viewBox. Values above `top` are drawn at the top edge.
 */
export function polylinePoints(
  points: readonly ChartPoint[],
  end: number,
  windowMs: number,
  top: number,
): string {
  const start = end - windowMs;
  const scale = top > 0 ? top : 1;
  return points
    .filter((point) => point.at >= start && point.at <= end)
    .map((point) => {
      const x = ((point.at - start) / windowMs) * CHART_WIDTH;
      const y = CHART_HEIGHT - (Math.min(point.value, scale) / scale) * CHART_HEIGHT;
      return `${round(x)},${round(y)}`;
    })
    .join(" ");
}

/**
 * The `points` attributes of one polyline per run: a new run starts after a
 * gap longer than `maxGapMs` (a reconnect, a closed console) and at a counter
 * reset, so the line never bridges time without samples.
 */
export function polylineRuns(
  points: readonly ChartPoint[],
  end: number,
  windowMs: number,
  top: number,
  maxGapMs: number = MAX_GAP_MS,
): string[] {
  const runs: ChartPoint[][] = [];
  let previous: ChartPoint | undefined;
  for (const point of inWindow(points, end, windowMs)) {
    const current = runs[runs.length - 1];
    if (
      current === undefined ||
      previous === undefined ||
      point.gapBefore === true ||
      point.at - previous.at > maxGapMs
    ) {
      runs.push([point]);
    } else {
      current.push(point);
    }
    previous = point;
  }
  return runs.map((run) => polylinePoints(run, end, windowMs, top));
}

/** A "nice" upper bound (1, 2 or 5 × 10^n) at or above `value`, so lines do not touch the top. */
export function niceTop(value: number): number {
  if (!Number.isFinite(value) || value <= 0) return 1;
  const exponent = 10 ** Math.floor(Math.log10(value));
  for (const step of [1, 2, 5, 10]) {
    if (value <= step * exponent) return step * exponent;
  }
  return 10 * exponent;
}

function round(value: number): number {
  return Math.round(value * 10) / 10;
}

/** Clock times without seconds: "9:22 PM" in a 12-hour locale, "09:22" in a 24-hour one. */
export function clockFormat(locale: string, timeZone: string | undefined): Intl.DateTimeFormat {
  const zone = timeZone !== undefined ? { timeZone } : {};
  const twelve = new Intl.DateTimeFormat(locale, { hour: "numeric" }).resolvedOptions().hour12;
  return new Intl.DateTimeFormat(locale, {
    hour: twelve === true ? "numeric" : "2-digit",
    minute: "2-digit",
    ...zone,
  });
}
