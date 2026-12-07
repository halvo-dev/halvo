import { useLingui } from "@lingui/react/macro";
import { useSyncExternalStore } from "react";
import { UsageBar, UsageDash, type UsageValue } from "@/components/ui/usage-meter";
import { formatPercent, mibToBytes, share } from "@/features/resources/resource-model";
import { freshReport } from "@/features/servers/server-overview-model";
import type { Server } from "@/lib/api";
import { formatBytes, getUnitSystem, subscribeUnitSystem } from "@/lib/format";
import { cn } from "@/lib/utils";

// TASK-0278 AC-02 (Sprig-style usage against limits): CPU, memory and disk of
// one server as a number plus a thin bar against its limit; TASK-0342 draws
// them with the app's one usage meter (components/ui/usage-meter.tsx). CPU and memory
// come from the last fresh daemon report of a running server (SPEC-0004 D15);
// disk is measured on the node and stays valid while the server is stopped.
// The bar repeats the number and is hidden from assistive technology.

export type { UsageValue };

export interface ServerUsage {
  cpu: UsageValue | undefined;
  memory: UsageValue | undefined;
  disk: UsageValue | undefined;
}

export function useServerUsage(server: Server, now: number): ServerUsage {
  const { t, i18n } = useLingui();
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const bytes = (value: number) => formatBytes(value, i18n.locale, units);
  const report = freshReport(server, now);
  let cpu: UsageValue | undefined;
  let memory: UsageValue | undefined;
  if (report !== undefined && report !== null) {
    const cpuLimit = server.limits.unlimited?.cpu === true ? 0 : server.limits.cpu_percent;
    cpu = {
      value: formatPercent(report.cpu_usage_percent, i18n.locale, 0),
      limit: cpuLimit > 0 ? `/ ${formatPercent(cpuLimit, i18n.locale, 0)}` : t`no limit`,
      share: cpuLimit > 0 ? share(report.cpu_usage_percent, cpuLimit) : undefined,
    };
    const memoryLimit = report.memory_limit_bytes;
    memory = {
      value: bytes(report.memory_bytes),
      limit: memoryLimit > 0 ? `/ ${bytes(memoryLimit)}` : t`no limit`,
      share: memoryLimit > 0 ? share(report.memory_bytes, memoryLimit) : undefined,
    };
  }
  let disk: UsageValue | undefined;
  const used = server.resources?.disk_used_bytes;
  if (used !== null && used !== undefined) {
    const unlimited = server.limits.unlimited?.disk === true;
    const quota = unlimited ? 0 : mibToBytes(server.limits.disk_mib);
    disk = {
      value: bytes(used),
      limit: quota > 0 ? `/ ${bytes(quota)}` : t`no limit`,
      share: quota > 0 ? share(used, quota) : undefined,
    };
  }
  return { cpu, memory, disk };
}

/**
 * The usage bar (0–100 of a limit) for lists and summaries: the app's one
 * usage meter bar (amber from 85 %, red from 95 %). Decorative. Without a
 * value it is the bare track (nothing to measure against).
 */
export function Meter({ value, className }: { value: number | undefined; className?: string }) {
  return <UsageBar share={value} className={cn("h-1 w-[4.5rem]", className)} />;
}

/** A dash with a spoken "no data", for values the list does not have. */
export const NoValue = UsageDash;
