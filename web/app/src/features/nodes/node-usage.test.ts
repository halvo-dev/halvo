// TASK-0280: the usage helpers of the node cards (node-usage.ts).
import { describe, expect, it } from "vitest";
import {
  cpuShareSeries,
  logicalCpus,
  nodeCpuPercent,
  nodeDiskUsage,
  nodeMemory,
  nodeMemoryUsage,
  usagePercent,
} from "@/features/nodes/node-usage";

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

describe("node card usage (TASK-0280)", () => {
  const GIB = 1024 ** 3;
  const reported = {
    usage: {
      sampled_at: "2026-11-30T20:00:00Z",
      cpu_pressure_avg10: 0,
      cpu_pressure_avg60: 0,
      memory_available_bytes: 6 * GIB,
      data_capacity_bytes: 100 * GIB,
      data_free_bytes: 40 * GIB,
      data_committed_bytes: 0,
    },
    allocation: {
      disk_allocated_bytes: 0,
      disk_allowed_bytes: null,
      disk_used_bytes: null,
      memory_allocated_mib: 0,
      memory_allowed_mib: null,
      memory_reserve_mib: 0,
      memory_total_mib: 16 * 1024,
      unlimited_disk_servers: 0,
      over_allowed: false,
    },
  };

  it("prefers the newest sample and falls back to the usage report", () => {
    expect(nodeMemoryUsage(reported, [sample(100)])).toEqual({ used: 10, total: 16 });
    expect(nodeMemoryUsage(reported, [])).toEqual({ used: 10 * GIB, total: 16 * GIB });
    expect(nodeMemoryUsage({}, undefined)).toBeUndefined();
    expect(nodeDiskUsage(reported, undefined)).toEqual({ used: 60 * GIB, total: 100 * GIB });
    expect(
      nodeDiskUsage({}, [{ ...sample(0), data_capacity_bytes: 10, data_free_bytes: 4 }]),
    ).toEqual({
      used: 6,
      total: 10,
    });
    expect(nodeDiskUsage({}, undefined)).toBeUndefined();
  });

  it("clamps percentages", () => {
    expect(usagePercent({ used: 5, total: 10 })).toBe(50);
    expect(usagePercent({ used: 20, total: 10 })).toBe(100);
    expect(usagePercent({ used: 1, total: 0 })).toBe(0);
  });

  it("turns samples into CPU shares of the capacity", () => {
    const node = { cpu_cores: [core([0, 1]), core([2, 3])] };
    expect(cpuShareSeries(node, [sample(2000), sample(5000)])).toEqual([
      { at: Date.parse("2026-11-30T20:00:00Z"), value: 50 },
      { at: Date.parse("2026-11-30T20:00:00Z"), value: 100 },
    ]);
    expect(cpuShareSeries({ cpu_cores: [] }, [sample(2000)])).toEqual([]);
    expect(cpuShareSeries(node, undefined)).toEqual([]);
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
});
