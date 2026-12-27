// TASK-0342: the stored usage history of one server (one sample per minute for
// 24 h, TASK-0343, SPEC-0004 D90), shown under the live meters:
// `GET /api/client/servers/{server_id}/resources/history?range=1h|6h|24h`
// (needs server.console.read).
import { queryOptions } from "@tanstack/react-query";
import type { StatsSample } from "@/features/console/use-console";
import { api, type Schemas, unwrap } from "@/lib/api";

export type HistoryRange = Schemas["ResourceHistoryRange"];
export const HISTORY_RANGES: readonly HistoryRange[] = ["1h", "6h", "24h"];

export const RANGE_MS: Record<HistoryRange, number> = {
  "1h": 60 * 60_000,
  "6h": 6 * 60 * 60_000,
  "24h": 24 * 60 * 60_000,
};

export type ResourceHistory = Schemas["ResourceHistory"];
export type ResourceHistoryPoint = Schemas["ResourceHistoryPoint"];
export type ResourceHistoryLimits = Schemas["ResourceHistoryLimits"];

/** A new stored sample arrives once a minute. */
const HISTORY_REFRESH_MS = 60_000;

export function resourceHistoryQueryOptions(serverId: string, range: HistoryRange) {
  return queryOptions({
    queryKey: ["servers", "detail", serverId, "resource-history", range] as const,
    // The signal cancels a range's request when the chips switch away from it.
    queryFn: ({ signal }) =>
      unwrap(
        api.GET("/api/client/servers/{server_id}/resources/history", {
          params: { path: { server_id: serverId }, query: { range } },
          signal,
        }),
      ),
    refetchInterval: HISTORY_REFRESH_MS,
    retry: false,
  });
}

export type HistoryMetric = "cpu" | "memory" | "network";

export interface TimedValue {
  at: number;
  value: number;
  /** The line breaks before this point (a missing live interval or a counter reset). */
  breakBefore?: boolean;
}

/** Live samples further apart than this are a missing interval (TASK-0343's rule). */
export const LIVE_GAP_MS = 90_000;

/** The chart takes a live sample every 10 s; the node may send one every second. */
const LIVE_STEP_MS = 10_000;
/** The nodes' clocks are not exact: a sample a little early still counts. */
const LIVE_STEP_SLACK_MS = 500;

/**
 * The samples the chart needs: one per step, so that a second's peak is not a
 * spike beside the stored minutes, and both sides of a gap or a restart.
 */
function thinned(samples: readonly StatsSample[]): StatsSample[] {
  const kept: StatsSample[] = [];
  let previous: StatsSample | undefined;
  for (const sample of samples) {
    const last = kept[kept.length - 1];
    if (last === undefined || previous === undefined) {
      kept.push(sample);
    } else if (
      sample.at - previous.at > LIVE_GAP_MS ||
      sample.network_rx_bytes < previous.network_rx_bytes ||
      sample.network_tx_bytes < previous.network_tx_bytes
    ) {
      if (last !== previous) kept.push(previous);
      kept.push(sample);
    } else if (sample.at - last.at >= LIVE_STEP_MS - LIVE_STEP_SLACK_MS) {
      kept.push(sample);
    }
    previous = sample;
  }
  return kept;
}

/**
 * The stored minutes of one metric followed by the live samples of this page
 * (every 10 s) after the newest stored minute, so the right edge is current
 * while the page is open. Live network rates come from consecutive counters;
 * after a gap of more than 90 s or a counter that went back (container
 * restart) the baseline starts over and the line breaks, as the panel does
 * for the stored minutes.
 */
export function historySeries(
  history: ResourceHistory | undefined,
  live: readonly StatsSample[],
  metric: HistoryMetric,
): TimedValue[][] {
  const stored = (history?.points ?? [])
    .map((point) => ({ at: Date.parse(point.t), point }))
    .filter((entry) => Number.isFinite(entry.at))
    .sort((a, b) => a.at - b.at);
  const lastStored = stored[stored.length - 1]?.at ?? Number.NEGATIVE_INFINITY;
  const samples = thinned([...live].sort((a, b) => a.at - b.at));
  if (metric === "network") {
    const rx: TimedValue[] = stored.map(({ at, point }) => ({ at, value: point.rx_bytes_per_s }));
    const tx: TimedValue[] = stored.map(({ at, point }) => ({ at, value: point.tx_bytes_per_s }));
    let baseline: StatsSample | undefined;
    let broken = false;
    for (const sample of samples) {
      if (baseline === undefined) {
        baseline = sample;
        continue;
      }
      const elapsed = sample.at - baseline.at;
      const rxDelta = sample.network_rx_bytes - baseline.network_rx_bytes;
      const txDelta = sample.network_tx_bytes - baseline.network_tx_bytes;
      if (elapsed > LIVE_GAP_MS || rxDelta < 0 || txDelta < 0) {
        // No rate across a missing interval or a reset: new baseline, new segment.
        baseline = sample;
        broken = true;
        continue;
      }
      baseline = sample;
      if (elapsed <= 0 || sample.at <= lastStored) continue;
      const seconds = elapsed / 1000;
      rx.push({ at: sample.at, value: rxDelta / seconds, breakBefore: broken });
      tx.push({ at: sample.at, value: txDelta / seconds, breakBefore: broken });
      broken = false;
    }
    return [rx, tx];
  }
  const read =
    metric === "cpu"
      ? (point: ResourceHistoryPoint) => point.cpu_percent
      : (point: ResourceHistoryPoint) => point.memory_bytes;
  const readLive =
    metric === "cpu"
      ? (sample: StatsSample) => sample.cpu_usage_permille / 10
      : (sample: StatsSample) => sample.memory_current_bytes;
  const series: TimedValue[] = stored.map(({ at, point }) => ({ at, value: read(point) }));
  let previous: StatsSample | undefined;
  for (const sample of samples) {
    const gap = previous !== undefined && sample.at - previous.at > LIVE_GAP_MS;
    previous = sample;
    if (sample.at <= lastStored) continue;
    series.push({ at: sample.at, value: readLive(sample), breakBefore: gap });
  }
  return [series];
}
