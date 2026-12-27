// TASK-0592: bounds and address rules of the container defaults of a node
// (NodeSettings, TASK-0508). Early feedback only; the panel checks every value
// again and knows more addresses it must refuse (S-15).
import { canonicalIp } from "@/features/allocations/ports";
import type { NodeSettings, Schemas } from "@/lib/api";

export const CONTAINER_LIMITS = {
  pids: { min: 1, max: 32_768 },
  tmpfs_size_mib: { min: 1, max: 4096 },
  console_lines_per_second: { min: 1, max: 20_000 },
  console_backlog_lines: { min: 1, max: 5000 },
} as const;
export type ContainerNumberField = keyof typeof CONTAINER_LIMITS;
export type ContainerSwitchField = "tmpfs_exec" | "chown_on_start";

/** The contract defaults of the numeric fields. */
export const CONTAINER_DEFAULTS: Record<ContainerNumberField, number> = {
  pids: 512,
  tmpfs_size_mib: 100,
  console_lines_per_second: 2000,
  console_backlog_lines: 500,
};

export const DNS_SERVERS_MAX = 3;

export interface DnsProblem {
  kind: "invalid" | "refused" | "duplicate" | "too_many";
  /** The address the problem is about ("" for too many). */
  value: string;
}

/** An address no container may use as its resolver, whatever the node. */
export function isRefused(ip: string): boolean {
  if (!ip.includes(":")) {
    const [first = 0, second = 0] = ip.split(".").map(Number);
    return first === 0 || first === 127 || first >= 224 || (first === 169 && second === 254);
  }
  // Canonical text: ::, ::1, IPv4-compatible and IPv4-mapped addresses start with "::".
  return /^(?:::(?:$|1$|ffff:|[0-9a-f]{1,4}(?::[0-9a-f]{1,4})?$)|fe[89ab][0-9a-f]:|ff[0-9a-f]{2}:)/.test(
    ip,
  );
}

/** Reads up to three resolver addresses, separated by lines, spaces or commas. */
export function parseDnsServers(text: string): { servers: string[]; problem?: DnsProblem } {
  const servers: string[] = [];
  for (const value of text.split(/[\s,]+/)) {
    if (value === "") continue;
    const ip = canonicalIp(value);
    if (ip === undefined) return { servers, problem: { kind: "invalid", value } };
    if (isRefused(ip)) return { servers, problem: { kind: "refused", value } };
    if (servers.includes(ip)) return { servers, problem: { kind: "duplicate", value } };
    servers.push(ip);
  }
  if (servers.length > DNS_SERVERS_MAX) {
    return { servers, problem: { kind: "too_many", value: "" } };
  }
  return { servers };
}

/** Why the node does not apply a stored default (NodeSettings.unapplied_fields). */
export function unappliedReason(
  settings: NodeSettings | undefined,
  field: Schemas["UnappliedNodeSetting"]["field"],
): Schemas["UnappliedNodeSetting"]["reason"] | undefined {
  return settings?.unapplied_fields?.find((entry) => entry.field === field)?.reason;
}
