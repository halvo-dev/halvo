import { describe, expect, it } from "vitest";
import {
  latestReading,
  latestStoredMemory,
  NODE_BUCKET_MS,
  type NodeSample,
  usageBuckets,
  usagePercent,
  usageWindow,
} from "@/features/admin-dashboard/dashboard-usage-model";
import { makeResourceNode } from "@/mocks/fixtures";

const START = Date.parse("2026-12-25T18:00:00Z");
const core = (logical_cpus: number[]) => ({
  index: 0,
  logical_cpus,
  server_id: null,
  desired: false,
  running: false,
  contention_acknowledged: false,
});
const FIRST = makeResourceNode({ cpu_cores: [core([0])] });
const SECOND = makeResourceNode({
  id: "node_01jd0000000000000000000002",
  cpu_cores: [core([0, 1, 2, 3])],
});

function sample(seconds: number, cpu: number, memoryTotal: number, memoryUsed: number): NodeSample {
  return {
    sampled_at: new Date(START + seconds * 1000).toISOString(),
    cpu_usage_permille: cpu,
    memory_total_bytes: memoryTotal,
    memory_available_bytes: memoryTotal - memoryUsed,
    data_capacity_bytes: 0,
    data_free_bytes: 0,
  };
}

describe("dashboard resource history", () => {
  it("uses the last valid sample per node in a UTC minute and weights each metric by capacity", () => {
    const { buckets, contributors } = usageBuckets(
      [
        { node: FIRST, samples: [sample(25, 1000, 8, 8), sample(0, 0, 8, 0)] },
        { node: SECOND, samples: [sample(50, 1000, 32, 4), sample(59, -1, 0, 0)] },
      ],
      START,
      START + NODE_BUCKET_MS,
    );
    expect(buckets).toEqual([
      {
        at: START,
        cpu: { at: START + 50_000, used: 2, total: 5, count: 2 },
        memory: { at: START + 50_000, used: 12, total: 40, count: 2 },
      },
    ]);
    expect(contributors.size).toBe(2);
    expect(
      buckets.flatMap((bucket) => (bucket.cpu === undefined ? [] : [usagePercent(bucket.cpu)])),
    ).toEqual([40]);
    expect(
      buckets.flatMap((bucket) =>
        bucket.memory === undefined ? [] : [usagePercent(bucket.memory)],
      ),
    ).toEqual([30]);
  });

  it("keeps empty minutes, invalid capacity and samples outside the window out of the series", () => {
    const { buckets } = usageBuckets(
      [
        {
          node: FIRST,
          samples: [sample(-1, 500, 8, 2), sample(0, 250, 8, 2), sample(180, 500, 8, 2)],
        },
        { node: { ...SECOND, cpu_cores: null }, samples: [sample(120, 1000, 32, 8)] },
      ],
      START,
      START + 3 * NODE_BUCKET_MS,
    );
    expect(buckets.map((bucket) => bucket.at)).toEqual([START, START + 2 * NODE_BUCKET_MS]);
    expect(buckets[1]?.cpu).toBeUndefined();
    expect(latestReading(buckets, "cpu")).toMatchObject({ at: START, total: 1 });
    expect(latestReading(buckets, "memory")).toMatchObject({
      at: START + 120_000,
      total: 32,
      used: 8,
    });
  });

  it("keeps a timestamped stored memory reading when in-memory history is empty", () => {
    const node = makeResourceNode();
    expect(latestStoredMemory([{ ...node, usage: null }])).toBeUndefined();
    const memory = latestStoredMemory([node]);
    expect(memory?.at).toBe(Date.parse(node.usage?.sampled_at ?? ""));
    expect(memory?.used).toBeGreaterThan(0);
    expect(memory?.total).toBeGreaterThan(memory?.used ?? 0);
  });

  it("leaves the running minute out until every node of the minute before has reported", () => {
    const minuteBefore = [sample(-50, 500, 8, 2), sample(-20, 500, 8, 2)];
    const both = (second: NodeSample[]) => [
      { node: FIRST, samples: [...minuteBefore, sample(5, 500, 8, 2)] },
      { node: SECOND, samples: [sample(-40, 1000, 32, 8), ...second] },
    ];
    // Only one of two nodes has reported since 18:00: the window still ends there.
    const waiting = usageWindow(both([]), START + 20_000);
    expect(waiting.to).toBe(START);
    expect(latestReading(waiting.buckets, "cpu")).toMatchObject({ count: 2, total: 5 });
    // Both have: the minute counts.
    const complete = usageWindow(both([sample(15, 1000, 32, 8)]), START + 20_000);
    expect(complete.to).toBe(START + NODE_BUCKET_MS);
    expect(latestReading(complete.buckets, "cpu")).toMatchObject({
      at: START + 15_000,
      count: 2,
      total: 5,
    });
  });

  it("does not wait for a node that stopped reporting", () => {
    const window = usageWindow(
      [
        { node: FIRST, samples: [sample(-20, 500, 8, 2), sample(5, 500, 8, 2)] },
        { node: SECOND, samples: [sample(-300, 1000, 32, 8)] },
      ],
      START + 20_000,
    );
    expect(window.to).toBe(START + NODE_BUCKET_MS);
    expect(window.contributors.size).toBe(2);
    expect(latestReading(window.buckets, "cpu")).toMatchObject({ count: 1, total: 1 });
  });

  it("never averages percentages: a busy small node barely moves a large idle one", () => {
    const { buckets } = usageWindow(
      [
        { node: FIRST, samples: [sample(5, 1000, 8, 8)] },
        { node: SECOND, samples: [sample(5, 0, 32, 0)] },
      ],
      START + 20_000,
    );
    const cpu = latestReading(buckets, "cpu");
    // One of five cores, not the mean of 100 % and 0 %.
    expect(cpu === undefined ? undefined : usagePercent(cpu)).toBe(20);
  });
});
