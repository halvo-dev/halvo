import { logicalCpus } from "@/features/admin-dashboard/relief-model";
import { mibToBytes } from "@/features/resources/resource-model";
import type { Node, Schemas } from "@/lib/api";

export const DASHBOARD_NODES = 6;
export const NODE_BUCKET_MS = 60_000;
export const NODE_HISTORY_MS = 60 * NODE_BUCKET_MS;

export type NodeSample = Schemas["NodeStatsSample"];
export type Metric = "cpu" | "memory";

interface Value {
  at: number;
  used: number;
  total: number;
}

export interface Reading extends Value {
  count: number;
}

export interface NodeSeries {
  node: Node;
  samples: readonly NodeSample[];
}

export interface UsageBucket {
  at: number;
  cpu: Reading | undefined;
  memory: Reading | undefined;
}

function value(at: number, used: number, total: number): Value | undefined {
  return Number.isFinite(at) &&
    Number.isFinite(used) &&
    Number.isFinite(total) &&
    used >= 0 &&
    total > 0 &&
    used <= total
    ? { at, used, total }
    : undefined;
}

function sampleValue(sample: NodeSample, at: number, cpus: number, metric: Metric) {
  return metric === "cpu"
    ? value(at, sample.cpu_usage_permille / 1000, cpus)
    : value(
        at,
        sample.memory_total_bytes - sample.memory_available_bytes,
        sample.memory_total_bytes,
      );
}

function combine(readings: Iterable<Value>): Reading | undefined {
  let at = Number.NEGATIVE_INFINITY;
  let count = 0;
  let used = 0;
  let total = 0;
  for (const reading of readings) {
    at = Math.max(at, reading.at);
    count += 1;
    used += reading.used;
    total += reading.total;
  }
  return count > 0 ? { at, count, used, total } : undefined;
}

const METRICS = ["cpu", "memory"] as const;
type Contributions = Record<Metric, Map<string, Value>>;

/**
 * Align to UTC minutes, taking the newest valid sample of each node per
 * metric and minute. Sum usage and capacity before computing a percentage.
 * The bucket time is the chart position; the reading keeps the actual time.
 */
export function usageBuckets(nodes: readonly NodeSeries[], from: number, to: number) {
  const buckets = new Map<number, Contributions>();
  const contributors = new Set<string>();
  for (const { node, samples } of nodes) {
    const cpus = logicalCpus(node);
    for (const sample of samples) {
      const at = Date.parse(sample.sampled_at);
      if (!Number.isFinite(at) || at < from || at >= to) continue;
      const minute = Math.floor(at / NODE_BUCKET_MS) * NODE_BUCKET_MS;
      for (const metric of METRICS) {
        const reading = sampleValue(sample, at, cpus, metric);
        if (reading === undefined) continue;
        const bucket = buckets.get(minute) ?? { cpu: new Map(), memory: new Map() };
        const previous = bucket[metric].get(node.id);
        if (previous === undefined || at > previous.at) bucket[metric].set(node.id, reading);
        buckets.set(minute, bucket);
        contributors.add(node.id);
      }
    }
  }
  return {
    contributors,
    buckets: [...buckets.entries()]
      .sort(([a], [b]) => a - b)
      .map(
        ([at, { cpu, memory }]): UsageBucket => ({
          at,
          cpu: combine(cpu.values()),
          memory: combine(memory.values()),
        }),
      ),
  };
}

/**
 * The last hour of `nodes`. The running minute joins only once every node that
 * reported in the minute before has reported in it too: until then its sum
 * covers fewer nodes, and the newest value would jump each minute.
 */
export function usageWindow(nodes: readonly NodeSeries[], now: number) {
  const minute = Math.floor(now / NODE_BUCKET_MS) * NODE_BUCKET_MS;
  const newest = usageBuckets(nodes, minute - NODE_BUCKET_MS, minute + NODE_BUCKET_MS).buckets;
  const running = newest.find((bucket) => bucket.at === minute);
  const previous = newest.find((bucket) => bucket.at < minute);
  const incomplete = METRICS.some(
    (metric) => (running?.[metric]?.count ?? 0) < (previous?.[metric]?.count ?? 0),
  );
  const to = incomplete ? minute : minute + NODE_BUCKET_MS;
  const from = to - NODE_HISTORY_MS;
  return { from, to, ...usageBuckets(nodes, from, to) };
}

/** Memory survives a panel restart in the node's stored usage snapshot. */
export function storedMemory(node: Node): Value | undefined {
  const mib = node.allocation?.memory_total_mib;
  if (node.usage == null || mib == null) return undefined;
  const total = mibToBytes(mib);
  return value(Date.parse(node.usage.sampled_at), total - node.usage.memory_available_bytes, total);
}

/** Use the newest reporting minute, with the same weighting as the chart. */
export function latestReading(buckets: readonly UsageBucket[], metric: Metric) {
  return buckets.findLast((bucket) => bucket[metric] !== undefined)?.[metric];
}

/** Last known memory when the history is empty or predates the stored report. */
export function latestStoredMemory(nodes: readonly Node[]): Reading | undefined {
  const readings = nodes.flatMap((node) => storedMemory(node) ?? []);
  const newest = Math.max(...readings.map((reading) => reading.at));
  const minute = Math.floor(newest / NODE_BUCKET_MS);
  return combine(readings.filter((reading) => Math.floor(reading.at / NODE_BUCKET_MS) === minute));
}

export function usagePercent(reading: Value) {
  return (100 * reading.used) / reading.total;
}
