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
