// The usage of a node as numbers: CPU share, memory and data disk from its
// samples or its last report. Pure functions, shared by the node cards, the
// node page and the dashboard; no data stays undefined, never a zero.
import type { Node, Schemas } from "@/lib/api";

type NodeSample = Schemas["NodeStatsSample"];

/** Logical CPUs the node reported (cpu_usage_permille: 1000 = one of them); 0 when unknown. */
export function logicalCpus(node: Pick<Node, "cpu_cores">): number {
  return (node.cpu_cores ?? []).reduce((sum, core) => sum + core.logical_cpus.length, 0);
}

/**
 * The node's CPU load as a share of its whole capacity (0–100), from the
 * newest sample; undefined without a sample or without a known CPU count.
 */
export function nodeCpuPercent(
  node: Pick<Node, "cpu_cores">,
  samples: readonly NodeSample[] | undefined,
): number | undefined {
  const last = samples?.[samples.length - 1];
  const cpus = logicalCpus(node);
  if (last === undefined || cpus === 0) return undefined;
  return Math.min(100, Math.max(0, last.cpu_usage_permille / (cpus * 10)));
}

/** Memory in use from the newest sample, or undefined. */
export function nodeMemory(
  samples: readonly NodeSample[] | undefined,
): { used: number; total: number } | undefined {
  const last = samples?.[samples.length - 1];
  if (last === undefined || last.memory_total_bytes <= 0) return undefined;
  return {
    used: Math.max(0, last.memory_total_bytes - last.memory_available_bytes),
    total: last.memory_total_bytes,
  };
}

/** Used and total bytes of one resource. */
export interface Usage {
  used: number;
  total: number;
}

/**
 * Memory in use: the newest sample, else the node's last usage report
 * against its total memory (a node whose samples are not available).
 */
export function nodeMemoryUsage(
  node: Pick<Node, "usage" | "allocation">,
  samples: readonly NodeSample[] | undefined,
): Usage | undefined {
  const fromSamples = nodeMemory(samples);
  if (fromSamples !== undefined) return fromSamples;
  const totalMib = node.allocation?.memory_total_mib;
  const available = node.usage?.memory_available_bytes;
  if (totalMib === null || totalMib === undefined || totalMib <= 0 || available === undefined) {
    return undefined;
  }
  const total = totalMib * 1024 * 1024;
  return { used: Math.min(total, Math.max(0, total - available)), total };
}

/** The data disk in use: the newest sample, else the node's last usage report. */
export function nodeDiskUsage(
  node: Pick<Node, "usage">,
  samples: readonly NodeSample[] | undefined,
): Usage | undefined {
  const last = samples?.[samples.length - 1];
  const capacity = last?.data_capacity_bytes ?? node.usage?.data_capacity_bytes;
  const free = last !== undefined ? last.data_free_bytes : node.usage?.data_free_bytes;
  if (capacity === undefined || free === undefined || capacity <= 0) return undefined;
  return { used: Math.min(capacity, Math.max(0, capacity - free)), total: capacity };
}

/** One mount of the node with what Halvo keeps on it. */
export interface DiskReading extends Usage {
  mount: string;
  purposes: Schemas["NodeDisk"]["purposes"];
}

export interface HostReading {
  /** The load averages of 1, 5 and 15 minutes (1 = one logical CPU). */
  load: [number, number, number] | undefined;
  /** `total` 0: the node has no swap. */
  swap: Usage | undefined;
  disks: DiskReading[] | undefined;
}

/**
 * Load, swap and disks of a node (NodeLink v1.13): load and swap from the newest
 * sample, the disks from the latest report. What the node did not send stays
 * undefined.
 */
export function hostReading(stats: Schemas["NodeStats"]): HostReading {
  const last = stats.samples[stats.samples.length - 1];
  const load1 = last?.load_avg1_permille;
  const load5 = last?.load_avg5_permille;
  const load15 = last?.load_avg15_permille;
  const swapTotal = last?.swap_total_bytes;
  const swapUsed = last?.swap_used_bytes;
  const disks = (stats.disks ?? []).filter((disk) => disk.total_bytes > 0);
  return {
    load:
      load1 !== undefined && load5 !== undefined && load15 !== undefined
        ? [load1 / 1000, load5 / 1000, load15 / 1000]
        : undefined,
    swap:
      swapTotal !== undefined && swapUsed !== undefined
        ? { used: Math.min(swapTotal, Math.max(0, swapUsed)), total: swapTotal }
        : undefined,
    disks:
      disks.length > 0
        ? disks.map((disk) => ({
            mount: disk.mount_point,
            purposes: disk.purposes,
            used: Math.min(disk.total_bytes, Math.max(0, disk.used_bytes)),
            total: disk.total_bytes,
          }))
        : undefined,
  };
}

/** A share in percent (0–100) of `usage`. */
export function usagePercent(usage: Usage): number {
  return usage.total > 0 ? Math.min(100, Math.max(0, (usage.used / usage.total) * 100)) : 0;
}

/**
 * The node's CPU load as a share of its capacity (0–100) per sample, oldest
 * first, for the sparkline; empty without a known CPU count.
 */
export function cpuShareSeries(
  node: Pick<Node, "cpu_cores">,
  samples: readonly NodeSample[] | undefined,
): { at: number; value: number }[] {
  const cpus = logicalCpus(node);
  if (cpus === 0 || samples === undefined) return [];
  return samples
    .map((sample) => ({
      at: Date.parse(sample.sampled_at),
      value: Math.min(100, Math.max(0, sample.cpu_usage_permille / (cpus * 10))),
    }))
    .filter((point) => !Number.isNaN(point.at));
}

/** The usage chart's interval and window: the panel keeps one hour of samples. */
export const HISTORY_INTERVAL_MS = 60_000;
const HISTORY_WINDOW_MS = 60 * HISTORY_INTERVAL_MS;
/** A newest sample older than this is not "now" (the daemon reports every 10 s). */
const HISTORY_FRESH_MS = 90_000;

/** What was in use at one time, in the metric's own unit; undefined when the sample does not say. */
interface NodeReading {
  at: number;
  /** Cores (1 = one logical CPU at full load). */
  cpu: number;
  memory: Usage | undefined;
  disk: Usage | undefined;
}

/** The least and the most of a value over the window. */
export interface Range {
  min: number;
  max: number;
}

export interface NodeHistory {
  /** The chart's window [from, to). */
  from: number;
  to: number;
  /** Logical CPUs of the node; 0 when unknown (then there is no CPU share). */
  cpus: number;
  /** The newest reading of every minute that has one, oldest first. */
  minutes: NodeReading[];
  latest: NodeReading | undefined;
  /** The newest reading is recent enough to be called "now". */
  current: boolean;
  /** Over every sample of the window, not only the drawn ones. */
  cpu: Range | undefined;
  memory: Range | undefined;
  disk: Range | undefined;
}

function readingOf(sample: NodeSample): NodeReading {
  const memory = sample.memory_total_bytes;
  const disk = sample.data_capacity_bytes;
  return {
    at: Date.parse(sample.sampled_at),
    cpu: Math.max(0, sample.cpu_usage_permille / 1000),
    memory:
      memory > 0
        ? { used: Math.max(0, memory - sample.memory_available_bytes), total: memory }
        : undefined,
    disk: disk > 0 ? { used: Math.max(0, disk - sample.data_free_bytes), total: disk } : undefined,
  };
}

function rangeOf(values: readonly (number | undefined)[]): Range | undefined {
  const known = values.filter((value) => value !== undefined);
  if (known.length === 0) return undefined;
  return known.reduce(
    (range, value) => ({ min: Math.min(range.min, value), max: Math.max(range.max, value) }),
    { min: Number.POSITIVE_INFINITY, max: Number.NEGATIVE_INFINITY },
  );
}

/**
 * The last hour of a node, one reading per minute (the newest one, as on the
 * dashboard). The window ends with the newest sample while the node reports,
 * and at `now` once it is stale, so an outage shows as a gap up to today.
 */
export function nodeHistory(
  node: Pick<Node, "cpu_cores">,
  samples: readonly NodeSample[],
  now: number,
): NodeHistory {
  const readings = samples
    .map(readingOf)
    .filter((reading) => Number.isFinite(reading.at))
    .toSorted((a, b) => a.at - b.at);
  const newest = readings[readings.length - 1]?.at;
  const current = newest !== undefined && now - newest <= HISTORY_FRESH_MS;
  const minuteOf = (at: number) => Math.floor(at / HISTORY_INTERVAL_MS) * HISTORY_INTERVAL_MS;
  const to = minuteOf(current ? newest : Math.max(now, newest ?? now)) + HISTORY_INTERVAL_MS;
  const from = to - HISTORY_WINDOW_MS;
  const shown = readings.filter((reading) => reading.at >= from);
  const minutes = new Map<number, NodeReading>();
  for (const reading of shown) minutes.set(minuteOf(reading.at), reading);
  return {
    from,
    to,
    cpus: logicalCpus(node),
    minutes: [...minutes].map(([at, reading]) => ({ ...reading, at })),
    latest: shown[shown.length - 1],
    current,
    cpu: rangeOf(shown.map((reading) => reading.cpu)),
    memory: rangeOf(shown.map((reading) => reading.memory?.used)),
    disk: rangeOf(shown.map((reading) => reading.disk?.used)),
  };
}
