import { describe, expect, it } from "vitest";
import {
  contourCount,
  logicalCpus,
  meterTone,
  nodeCpuPercent,
  nodeMemory,
  RING_COUNT,
  reliefSeed,
  ringPoints,
} from "@/features/admin-dashboard/relief-model";

const core = (logical: number[]) => ({
  index: 0,
  logical_cpus: logical,
  server_id: null,
  desired: false,
  running: false,
  contention_acknowledged: false,
});

const sample = (permille: number) => ({
  sampled_at: "2026-11-30T20:00:00Z",
  cpu_usage_permille: permille,
  memory_total_bytes: 16,
  memory_available_bytes: 6,
  data_capacity_bytes: 1,
  data_free_bytes: 1,
});

describe("node relief (TASK-0266)", () => {
  it("draws one ring per 12.5 % CPU, at least one and at most eight", () => {
    expect(contourCount(0)).toBe(1);
    expect(contourCount(24.9)).toBe(1);
    expect(contourCount(25)).toBe(2);
    expect(contourCount(38)).toBe(3);
    expect(contourCount(71)).toBe(5);
    expect(contourCount(100)).toBe(RING_COUNT);
    expect(contourCount(250)).toBe(RING_COUNT);
    expect(contourCount(Number.NaN)).toBe(1);
  });

  it("takes the CPU share of the whole node from the newest sample", () => {
    const node = { cpu_cores: [core([0, 4]), core([1, 5])] };
    expect(logicalCpus(node)).toBe(4);
    expect(nodeCpuPercent(node, [sample(100), sample(1600)])).toBe(40);
    expect(nodeCpuPercent(node, [sample(9000)])).toBe(100);
    // No sample or no reported CPUs: no data, never a made-up zero.
    expect(nodeCpuPercent(node, [])).toBeUndefined();
    expect(nodeCpuPercent(node, undefined)).toBeUndefined();
    expect(nodeCpuPercent({ cpu_cores: null }, [sample(500)])).toBeUndefined();
  });

  it("reads memory in use from the newest sample", () => {
    expect(nodeMemory([sample(1)])).toEqual({ used: 10, total: 16 });
    expect(nodeMemory([])).toBeUndefined();
  });

  it("keeps a node's terrain stable and the rings nested", () => {
    expect(reliefSeed("node_a")).toBe(reliefSeed("node_a"));
    expect(ringPoints(0, 1)).toBe(ringPoints(0, 1));
    expect(ringPoints(0, 1).split(" ")).toHaveLength(72);
    const width = (points: string) => {
      const xs = points.split(" ").map((point) => Number(point.split(",")[0]));
      return Math.max(...xs) - Math.min(...xs);
    };
    expect(width(ringPoints(7, 1))).toBeLessThan(width(ringPoints(0, 1)));
  });

  it("tones meters like the mockup", () => {
    expect(meterTone(38)).toBe("neutral");
    expect(meterTone(71)).toBe("warning");
    expect(meterTone(90)).toBe("danger");
  });
});
