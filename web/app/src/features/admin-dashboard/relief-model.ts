// TASK-0266 (direction C "Nachtrelief"): the dashboard draws each node as
// terrain. One contour ring per 12.5 % of the node's CPU capacity, eight
// rings in all; the rings are fixed shapes (a node's seed), only how many are
// lit changes. Pure functions, so the geometry and the CPU share are tested
// without a DOM (the Nachtrelief mockup's `relief`).
import type { Node, Schemas } from "@/lib/api";

type NodeSample = Schemas["NodeStatsSample"];

/** CPU share of a node that one contour ring stands for, in percent. */
export const CONTOUR_STEP = 12.5;
export const RING_COUNT = 8;
/** The relief's drawing box (viewBox units). */
export const RELIEF_SIZE = 132;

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

/** Lit rings for a load: one per started 12.5 % above the first, at least one. */
export function contourCount(percent: number): number {
  if (!Number.isFinite(percent)) return 1;
  return Math.min(RING_COUNT, Math.max(1, Math.floor(percent / CONTOUR_STEP)));
}

/** A stable seed per node, so its terrain keeps its shape between renders and visits. */
export function reliefSeed(id: string): number {
  let hash = 0;
  for (const char of id) hash = (hash * 31 + (char.codePointAt(0) ?? 0)) % 10_007;
  return (hash % 628) / 100;
}

/** The SVG points of ring `index` (0 = outermost) of a relief with `seed`. */
export function ringPoints(index: number, seed: number, size = RELIEF_SIZE): string {
  const center = size / 2;
  const base = size * 0.46;
  const radius = base * (1 - (index / RING_COUNT) * 0.86);
  const points: string[] = [];
  for (let step = 0; step < 72; step += 1) {
    const angle = (step / 72) * 2 * Math.PI;
    const r =
      radius *
      (1 +
        0.1 * Math.sin(3 * angle + seed + index * 0.35) +
        0.05 * Math.sin(5 * angle + seed * 1.7 - index * 0.2));
    const x = center + r * Math.cos(angle);
    const y = center + r * Math.sin(angle) * 0.82;
    points.push(`${x.toFixed(1)},${y.toFixed(1)}`);
  }
  return points.join(" ");
}

/** A meter's tone: danger from 85 %, warning from 70 %, quiet below. */
export function meterTone(percent: number): "danger" | "warning" | "neutral" {
  if (percent >= 85) return "danger";
  if (percent >= 70) return "warning";
  return "neutral";
}

// TASK-0280: the node cards of /admin/nodes reuse the relief and add usage
// bars and a CPU sparkline of the samples' hour.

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
