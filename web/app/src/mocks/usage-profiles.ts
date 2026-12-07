// MOCK BUILDS ONLY. TASK-0342: the `usage-*` scenarios fill the console of
// Lobby (the `servers` seed) with ten minutes of stats frames for the usage
// meters: idle, busy, near the limits, without limits, without live values (the
// panel's last sample only) or with the node gone after the samples (the
// console drops and does not come back). The usage history of these
// scenarios is `mocks/usage-history-0342.ts` (temporary until TASK-0343).
import type { ServerMessage } from "@halvo/ws-types";
import type { Server } from "@/lib/api";

export const USAGE_SCENARIOS = [
  "usage-idle",
  "usage-busy",
  "usage-near",
  "usage-unlimited",
  "usage-none",
  "usage-offline",
  // Busy, but the usage history fails to load (the chart's error state).
  "usage-history-error",
] as const;
export type UsageScenario = (typeof USAGE_SCENARIOS)[number];

export type UsageProfile = "idle" | "busy" | "near" | "unlimited" | "none" | "offline";

/** The profile of a `usage-*` scenario; undefined for every other scenario. */
export function usageProfileOf(scenario: string): UsageProfile | undefined {
  const found = USAGE_SCENARIOS.find((candidate) => candidate === scenario);
  if (found === undefined) return undefined;
  if (found === "usage-history-error") return "busy";
  return found.slice("usage-".length) as UsageProfile;
}

const GIB = 1024 ** 3;
const FRAMES = 60;
const STEP_MS = 10_000;

interface Shape {
  cpuPermille: [number, number];
  memory: [number, number];
  memoryMax: number;
  disk: number;
  rxPerSecond: [number, number];
  txPerSecond: [number, number];
}

export const SHAPES: Record<Exclude<UsageProfile, "none">, Shape> = {
  idle: {
    cpuPermille: [18, 36],
    memory: [1.08 * GIB, 1.12 * GIB],
    memoryMax: 8 * GIB,
    disk: 2.4 * GIB,
    rxPerSecond: [800, 2_400],
    txPerSecond: [300, 900],
  },
  busy: {
    cpuPermille: [1_650, 2_600],
    memory: [5.1 * GIB, 5.9 * GIB],
    memoryMax: 8 * GIB,
    disk: 6.2 * GIB,
    rxPerSecond: [900_000, 2_600_000],
    txPerSecond: [280_000, 640_000],
  },
  near: {
    cpuPermille: [3_550, 3_960],
    memory: [7.55 * GIB, 7.9 * GIB],
    memoryMax: 8 * GIB,
    disk: 19.3 * GIB,
    rxPerSecond: [400_000, 1_200_000],
    txPerSecond: [150_000, 420_000],
  },
  unlimited: {
    cpuPermille: [1_650, 2_600],
    memory: [5.1 * GIB, 5.9 * GIB],
    memoryMax: 0,
    disk: 6.2 * GIB,
    rxPerSecond: [900_000, 2_600_000],
    txPerSecond: [280_000, 640_000],
  },
  offline: {
    cpuPermille: [1_650, 2_600],
    memory: [5.1 * GIB, 5.9 * GIB],
    memoryMax: 8 * GIB,
    disk: 6.2 * GIB,
    rxPerSecond: [900_000, 2_600_000],
    txPerSecond: [280_000, 640_000],
  },
};

/** A smooth, deterministic wave between `low` and `high` (no randomness: stable screenshots). */
function wave([low, high]: [number, number], index: number, phase: number): number {
  const t = index / (FRAMES - 1);
  const mix = 0.5 + 0.32 * Math.sin(t * 7.1 + phase) + 0.18 * Math.sin(t * 19.3 + phase * 2);
  return low + (high - low) * Math.min(1, Math.max(0, mix));
}

/** Ten minutes of stats frames ending now, with cumulative network counters. */
export function usageFrames(profile: UsageProfile): ServerMessage[] {
  if (profile === "none") return [];
  const shape = SHAPES[profile];
  const end = Date.now();
  let rx = 40_000_000;
  let tx = 12_000_000;
  return Array.from({ length: FRAMES }, (_, index) => {
    rx += Math.round(wave(shape.rxPerSecond, index, 0.4) * (STEP_MS / 1000));
    tx += Math.round(wave(shape.txPerSecond, index, 1.3) * (STEP_MS / 1000));
    return {
      type: "stats",
      sampled_at: new Date(end - (FRAMES - 1 - index) * STEP_MS).toISOString(),
      cpu_usage_permille: Math.round(wave(shape.cpuPermille, index, 2.1)),
      memory_current_bytes: Math.round(wave(shape.memory, index, 0.9)),
      memory_max_bytes: shape.memoryMax,
      network_rx_bytes: rx,
      network_tx_bytes: tx,
      disk_used_bytes: Math.round(shape.disk + index * 1_000_000),
      disk_state: "ok",
    };
  });
}

/** The panel's view of the server for the profile (limits and the last resource sample). */
export function applyUsageProfile(server: Server, profile: UsageProfile): Server {
  const applied = server.applied_resources;
  const resources = server.resources;
  if (applied === null || applied === undefined || resources === null || resources === undefined)
    return server;
  const unlimited = profile === "unlimited";
  const near = profile === "near";
  return {
    ...server,
    runtime_state: "running",
    limits: {
      ...server.limits,
      // The contract keeps numeric limits positive; "unlimited" is the flags.
      memory_mib: 8192,
      cpu_percent: 400,
      disk_mib: 20_480,
      unlimited: { cpu: unlimited, disk: unlimited },
    },
    crash_locked: false,
    last_crash: null,
    applied_resources: {
      ...applied,
      unlimited_cpu: unlimited,
      unlimited_disk: unlimited,
      cpu_percent: unlimited ? 0 : 400,
      memory_mib: unlimited ? 0 : 8192,
    },
    resources: {
      ...resources,
      sampled_at: new Date(Date.now() - 30_000).toISOString(),
      cpu_usage_percent: near ? 371.2 : profile === "idle" ? 2.4 : 182.4,
      memory_bytes: near ? 7.7 * GIB : profile === "idle" ? 1.1 * GIB : 5 * GIB,
      memory_limit_bytes: unlimited ? 0 : 8 * GIB,
      disk_used_bytes: near ? 19.3 * GIB : profile === "idle" ? 2.4 * GIB : 6.2 * GIB,
      disk_quota_bytes: unlimited ? 0 : 20 * GIB,
    },
  };
}
