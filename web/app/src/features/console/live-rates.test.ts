// Task: TASK-0590 AC-01. The rates of the meters come from two samples and the
// time between them; a restart, a gap or a paused tab never gives a peak.
import { describe, expect, it } from "vitest";
import { liveRates } from "@/features/console/live-rates";
import type { StatsSample } from "@/features/console/use-console";

const KIB = 1024;

/** A sample `at` ms with every counter at `kib` KiB (write twice, tx half of it). */
function sample(at: number, kib: number, io = true): StatsSample {
  return {
    at,
    sampled_at: new Date(at).toISOString(),
    cpu_usage_permille: 100,
    memory_current_bytes: 1,
    memory_max_bytes: 0,
    network_rx_bytes: kib * KIB,
    network_tx_bytes: (kib * KIB) / 2,
    disk_used_bytes: 1,
    disk_state: "ok",
    ...(io && { block_io: { read_bytes: kib * KIB, write_bytes: 2 * kib * KIB } }),
  };
}

const NO_RATE = { rx: undefined, tx: undefined, disk: { read: undefined, write: undefined } };
const rates = (kib: number) => ({
  rx: kib * KIB,
  tx: (kib * KIB) / 2,
  disk: { read: kib * KIB, write: 2 * kib * KIB },
});

describe("liveRates", () => {
  it("divides by the time between the samples, at either cadence", () => {
    expect(liveRates([sample(0, 0), sample(1_000, 100), sample(2_000, 150)])).toEqual(rates(50));
    expect(liveRates([sample(0, 0), sample(10_000, 100)])).toEqual(rates(10));
    // Late by a second: twice the bytes in twice the time.
    expect(liveRates([sample(0, 0), sample(1_000, 50), sample(3_000, 150)])).toEqual(rates(50));
  });

  it("needs a second sample", () => {
    expect(liveRates([])).toEqual({ rx: undefined, tx: undefined, disk: undefined });
    expect(liveRates([sample(0, 900)])).toEqual(NO_RATE);
  });

  it("takes an earlier base when two samples come close together", () => {
    // 10 KiB in 20 ms would read as 500 KiB/s.
    expect(liveRates([sample(0, 0), sample(980, 40), sample(1_000, 50)])).toEqual(rates(50));
    expect(liveRates([sample(0, 0), sample(20, 10)])).toEqual(NO_RATE);
  });

  it("has no rate after a restart until the next sample", () => {
    const before = [sample(0, 5_000), sample(1_000, 5_100)];
    expect(liveRates([...before, sample(2_000, 40)])).toEqual(NO_RATE);
    expect(liveRates([...before, sample(2_000, 40), sample(3_000, 60)])).toEqual(rates(20));
    // One counter is enough: the others may have grown past their old value.
    const disk = sample(2_000, 9_000);
    disk.block_io = { read_bytes: 0, write_bytes: 0 };
    expect(liveRates([...before, disk])).toEqual(NO_RATE);
    // The restart also counts when it lies between the newest sample and its base.
    expect(liveRates([sample(0, 10), sample(500, 0), sample(1_000, 50)])).toEqual(NO_RATE);
  });

  it("has no rate across a gap", () => {
    const later = [sample(0, 0), sample(60_000, 90_000)];
    expect(liveRates(later)).toEqual(NO_RATE);
    expect(liveRates([...later, sample(61_000, 90_030)])).toEqual(rates(30));
  });

  it("says nothing about the disk without its counters", () => {
    expect(liveRates([sample(0, 0, false), sample(10_000, 100, false)])).toEqual({
      ...rates(10),
      disk: undefined,
    });
    // The node was updated between two samples: the first counter is no rate.
    expect(liveRates([sample(0, 0, false), sample(1_000, 100)])).toEqual({
      ...rates(100),
      disk: NO_RATE.disk,
    });
  });
});
