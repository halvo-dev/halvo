// TASK-0592: bounds and address rules of the container defaults of a node
// (NodeSettings, TASK-0508). Early feedback only; the panel checks every value
// again and knows more addresses it must refuse (S-15).
import { canonicalIp } from "@/features/allocations/ports";
import type { DaemonSettings } from "@/features/nodes/node-ops-queries";
import type { NodeSettings, Schemas } from "@/lib/api";

export const CONTAINER_LIMITS = {
  pids: { min: 1, max: 32_768 },
  tmpfs_size_mib: { min: 1, max: 4096 },
  bridge_mtu: { min: 1280, max: 65_535 },
  console_lines_per_second: { min: 1, max: 20_000 },
  console_backlog_lines: { min: 1, max: 5000 },
} as const;
export type ContainerNumberField = keyof typeof CONTAINER_LIMITS;
export type ContainerSwitchField = "tmpfs_exec" | "chown_on_start";

/** The contract defaults of the numeric fields. An MTU of 0 is Docker's default. */
export const CONTAINER_DEFAULTS: Record<ContainerNumberField, number> = {
  pids: 512,
  tmpfs_size_mib: 100,
  bridge_mtu: 0,
  console_lines_per_second: 2000,
  console_backlog_lines: 500,
};

/** A stored number as the text of its input: Docker's default MTU is an empty field. */
export function numberText(field: ContainerNumberField, value: number): string {
  return field === "bridge_mtu" && value === 0 ? "" : String(value);
}

/** The number an input stands for, or undefined outside its bounds. */
export function parseNumber(field: ContainerNumberField, text: string): number | undefined {
  if (field === "bridge_mtu" && text === "") return 0;
  const { min, max } = CONTAINER_LIMITS[field];
  const value = Number(text);
  return /^\d+$/.test(text) && value >= min && value <= max ? value : undefined;
}

/**
 * The MTU the server network of a node has while the saved one is not in force
 * (0: Docker's default), otherwise undefined. The node reports it with its
 * values in force; a value it does not know or refused is not on its way.
 */
export function outdatedMtu(
  settings: NodeSettings | undefined,
  reported: DaemonSettings | undefined,
): number | undefined {
  const value = reported?.effective?.find(({ name }) => name === "bridge_mtu")?.value;
  if (value === undefined || value === null || !/^\d+$/.test(value)) return undefined;
  if (unappliedReason(settings, "bridge_mtu") !== undefined) return undefined;
  if (reported?.rejected_fields.some(({ field }) => field === "bridge_mtu") === true) {
    return undefined;
  }
  const inForce = Number(value);
  return inForce === (settings?.bridge_mtu ?? 0) ? undefined : inForce;
}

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
