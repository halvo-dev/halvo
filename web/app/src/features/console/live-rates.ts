// TASK-0590: the current rates of a server from the cumulative counters of its
// stats frames. A frame comes every second, from an older node every 10 s.
import { MAX_GAP_MS } from "@/components/charts/chart-model";
import type { StatsSample } from "@/features/console/use-console";

/** Two frames closer than this give no steady rate: an earlier one is the base. */
const MIN_SPAN_MS = 900;

/** Bytes per second; undefined while there is nothing to compare with. */
export interface LiveRates {
  rx: number | undefined;
  tx: number | undefined;
  /** Undefined when the node does not send the counters. */
  disk: { read: number | undefined; write: number | undefined } | undefined;
}

/** All counters since the container's start; they go back together, at a restart. */
function wentBack(from: StatsSample, to: StatsSample): boolean {
  return (
    to.network_rx_bytes < from.network_rx_bytes ||
    to.network_tx_bytes < from.network_tx_bytes ||
    (from.block_io !== undefined &&
      to.block_io !== undefined &&
      (to.block_io.read_bytes < from.block_io.read_bytes ||
        to.block_io.write_bytes < from.block_io.write_bytes))
  );
}

/**
 * The rates between the newest sample and the one before it, over the time that
 * lies between them. After a restart (a counter went back) and after a gap (a
 * reconnect, a paused console) there is no rate until the next sample, so
 * neither can show as a peak.
 */
export function liveRates(samples: readonly StatsSample[]): LiveRates {
  const newest = samples[samples.length - 1];
  const io = newest?.block_io;
  const none: LiveRates = {
    rx: undefined,
    tx: undefined,
    disk: io === undefined ? undefined : { read: undefined, write: undefined },
  };
  if (newest === undefined) return none;
  let next = newest;
  for (let index = samples.length - 2; index >= 0; index -= 1) {
    const base = samples[index];
    if (base === undefined || next.at - base.at > MAX_GAP_MS || wentBack(base, next)) return none;
    const span = newest.at - base.at;
    if (span >= MIN_SPAN_MS) {
      const perSecond = (to: number, from: number) => ((to - from) * 1000) / span;
      return {
        rx: perSecond(newest.network_rx_bytes, base.network_rx_bytes),
        tx: perSecond(newest.network_tx_bytes, base.network_tx_bytes),
        disk:
          io === undefined || base.block_io === undefined
            ? none.disk
            : {
                read: perSecond(io.read_bytes, base.block_io.read_bytes),
                write: perSecond(io.write_bytes, base.block_io.write_bytes),
              },
      };
    }
    next = base;
  }
  return none;
}
