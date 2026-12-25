import { useLingui } from "@lingui/react/macro";
import { useSyncExternalStore } from "react";
import {
  UsageBar,
  UsageDash,
  type UsageMetric,
  type UsageValue,
  usageLevel,
} from "@/components/ui/usage-meter";
import { formatPercent, mibToBytes, share } from "@/features/resources/resource-model";
import { formatUptime, freshReport } from "@/features/servers/server-overview-model";
import type { UsageReading } from "@/features/servers/server-row-cells";
import type { Server } from "@/lib/api";
import { formatBytes, getUnitSystem, subscribeUnitSystem } from "@/lib/format";
import { cn } from "@/lib/utils";

// TASK-0278 AC-02 (Sprig-style usage against limits): CPU, memory and disk of
// one server as a number plus a thin bar against its limit; TASK-0342 draws
// them with the app's one usage meter (components/ui/usage-meter.tsx). CPU and memory
// come from the last fresh daemon report of a running server (SPEC-0004 D15);
// disk is measured on the node and stays valid while the server is stopped.
// Alpenglow: a running server whose last report is too old keeps its last
// values, marked with their age (`reading`); a stopped one has none.
// The bar repeats the number and is hidden from assistive technology.

export type { UsageValue };

export interface ServerUsage {
  cpu: UsageValue | undefined;
  memory: UsageValue | undefined;
  disk: UsageValue | undefined;
  /** Where the CPU and memory values come from. */
  reading: UsageReading;
  /** The same for the disk, which is also known while the server is stopped. */
  diskReading: UsageReading;
  /** The configured limits as text ("/ 8 GiB"), for a dash without a value. */
  limits: { cpu: string; memory: string; disk: string };
}

export function useServerUsage(server: Server, now: number): ServerUsage {
  const { t, i18n } = useLingui();
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const bytes = (value: number) => formatBytes(value, i18n.locale, units);
  const percentLimit = (value: number) =>
    value > 0 ? `/ ${formatPercent(value, i18n.locale, 0)}` : t`no limit`;
  const bytesLimit = (value: number) => (value > 0 ? `/ ${bytes(value)}` : t`no limit`);

  const cpuLimit = server.limits.unlimited?.cpu === true ? 0 : server.limits.cpu_percent;
  const diskLimit = server.limits.unlimited?.disk === true ? 0 : mibToBytes(server.limits.disk_mib);

  const last = server.resources ?? undefined;
  const running = server.runtime_state === "running";
  const fresh = freshReport(server, now) !== undefined;
  const age = last !== undefined ? formatUptime(last.sampled_at, now, i18n.locale) : undefined;
  const reading: UsageReading =
    server.runtime_state === "offline"
      ? { kind: "offline" }
      : !running || last === undefined
        ? { kind: "unknown" }
        : fresh
          ? { kind: "live" }
          : age !== undefined
            ? { kind: "stale", age }
            : { kind: "unknown" };
  const report = reading.kind === "live" || reading.kind === "stale" ? last : undefined;

  let cpu: UsageValue | undefined;
  let memory: UsageValue | undefined;
  if (report !== undefined) {
    cpu = {
      value: formatPercent(report.cpu_usage_percent, i18n.locale, 0),
      limit: percentLimit(cpuLimit),
      share: cpuLimit > 0 ? share(report.cpu_usage_percent, cpuLimit) : undefined,
    };
    const memoryLimit = report.memory_limit_bytes;
    memory = {
      value: bytes(report.memory_bytes),
      limit: bytesLimit(memoryLimit),
      share: memoryLimit > 0 ? share(report.memory_bytes, memoryLimit) : undefined,
    };
  }
  let disk: UsageValue | undefined;
  const used = last?.disk_used_bytes;
  if (used !== null && used !== undefined) {
    disk = {
      value: bytes(used),
      limit: bytesLimit(diskLimit),
      share: diskLimit > 0 ? share(used, diskLimit) : undefined,
    };
  }
  return {
    cpu,
    memory,
    disk,
    reading,
    diskReading:
      disk === undefined
        ? { kind: "unknown" }
        : reading.kind === "stale"
          ? reading
          : { kind: "live" },
    limits: {
      cpu: percentLimit(cpuLimit),
      memory: bytesLimit(mibToBytes(server.limits.memory_mib)),
      disk: bytesLimit(diskLimit),
    },
  };
}

const LEVEL_RANK = { ok: 0, near: 1, full: 2 } as const;

/** The metric closest to its limit once one is near it (85 %); memory otherwise. */
export function criticalMetric(usage: Pick<ServerUsage, UsageMetric>): UsageMetric {
  let best: UsageMetric = "memory";
  for (const metric of ["cpu", "disk"] as const) {
    const rank = LEVEL_RANK[usageLevel(usage[metric]?.share)];
    const top = LEVEL_RANK[usageLevel(usage[best]?.share)];
    if (rank > top || (rank > 0 && rank === top && higher(usage[metric], usage[best]))) {
      best = metric;
    }
  }
  return best;
}

function higher(a: UsageValue | undefined, b: UsageValue | undefined): boolean {
  return (a?.share ?? 0) > (b?.share ?? 0);
}

/**
 * The usage bar (0–100 of a limit) for lists and summaries: the app's one
 * usage meter bar (amber from 85 %, red from 95 %), below that in the colour of
 * its `metric`, neutral without one. Decorative. Without a value it is the bare
 * track (nothing to measure against).
 */
export function Meter({
  value,
  metric,
  className,
}: {
  value: number | undefined;
  /** What the bar measures; leave it out for counts that are no CPU, memory or disk. */
  metric?: UsageMetric | undefined;
  className?: string;
}) {
  return <UsageBar share={value} metric={metric} className={cn("h-1 w-[4.5rem]", className)} />;
}

/** A dash with a spoken "no data", for values the list does not have. */
export const NoValue = UsageDash;
