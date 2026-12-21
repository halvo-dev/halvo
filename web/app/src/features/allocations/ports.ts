// Pure helpers of the node ports page (SPEC-0005 D3, D8; P-09).
import type { Allocation } from "@/lib/api";

export const PORT_ENTRY = /^\d{4,5}(-\d{4,5})?$/;
export const ALIAS_MAX = 255;

/** Splits the port field ("25565, 25570-25580 30000") into contract entries (D3). */
export function parsePorts(text: string): { entries: string[]; invalid: string[] } {
  const parts = text
    .split(/[\s,;]+/)
    .map((part) => part.trim())
    .filter((part) => part !== "");
  const invalid: string[] = [];
  for (const part of parts) {
    if (!PORT_ENTRY.test(part)) {
      invalid.push(part);
      continue;
    }
    const [from, to] = part.split("-").map(Number);
    const start = from ?? 0;
    const end = to ?? start;
    if (start < 1024 || end > 65535 || end < start || end - start >= 1000) invalid.push(part);
  }
  return { entries: parts, invalid };
}

export interface AddressGroup {
  ip: string;
  allocations: Allocation[];
  /** Ports with a desired holder (assigned to a server). */
  assigned: number;
}

/** Groups the loaded allocations by address, in the order the panel listed them. */
export function groupByAddress(allocations: readonly Allocation[]): AddressGroup[] {
  const groups = new Map<string, AddressGroup>();
  for (const allocation of allocations) {
    let group = groups.get(allocation.ip);
    if (group === undefined) {
      group = { ip: allocation.ip, allocations: [], assigned: 0 };
      groups.set(allocation.ip, group);
    }
    group.allocations.push(allocation);
    if (allocation.server_id !== null) group.assigned += 1;
  }
  return [...groups.values()];
}

export interface RangeUsage {
  /** Ports in the range. */
  span: number;
  /** Distinct port numbers in the range assigned to a server on any address. */
  assigned: number;
  /** Distinct port numbers in the range that exist but are free on every address. */
  free: number;
}

/**
 * How much of the owner range (D8) is taken, from the allocations the page has
 * loaded. The panel picks a port on the primary's address, so a port number
 * counts as taken once any address has it assigned.
 */
export function rangeUsage(
  range: { port_start: number; port_end: number },
  allocations: readonly Allocation[],
): RangeUsage {
  const span = Math.max(0, range.port_end - range.port_start + 1);
  const assigned = new Set<number>();
  const existing = new Set<number>();
  for (const allocation of allocations) {
    if (allocation.port < range.port_start || allocation.port > range.port_end) continue;
    existing.add(allocation.port);
    if (allocation.server_id !== null) assigned.add(allocation.port);
  }
  let free = 0;
  for (const port of existing) if (!assigned.has(port)) free += 1;
  return { span, assigned: assigned.size, free };
}

const IPV4_OCTET = "(25[0-5]|2[0-4]\\d|1\\d\\d|[1-9]?\\d)";
const IPV4 = new RegExp(`^${IPV4_OCTET}(\\.${IPV4_OCTET}){3}$`);

/**
 * TASK-0593 (F2-AO-03): a literal IPv4 or IPv6 address (no zone, no brackets,
 * no CIDR) in the text form the panel lists, or undefined. IPv4 must be four
 * plain decimal octets; IPv6 is parsed by the URL parser and compressed to
 * lowercase (an embedded IPv4 tail is kept as written). Early feedback only:
 * the panel parses the address again.
 */
export function canonicalIp(text: string): string | undefined {
  const value = text.trim();
  if (IPV4.test(value)) return value;
  if (!value.includes(":") || !/^[0-9a-fA-F:.]+$/.test(value)) return undefined;
  try {
    const host = new URL(`http://[${value}]/`).hostname;
    return value.includes(".") ? value.toLowerCase() : host.slice(1, -1);
  } catch {
    return undefined;
  }
}

export type IpChangeRow =
  | { kind: "move"; allocation: Allocation; to: string }
  /** Assigned to a server or still bound by a running container. */
  | { kind: "in_use"; allocation: Allocation; to: string }
  /** The target address already has this port. */
  | { kind: "conflict"; allocation: Allocation; to: string };

export interface IpChangePreview {
  rows: IpChangeRow[];
  moves: number;
  blocked: number;
}

/**
 * The diff of a bulk address change (bulkUpdateNodeAllocationIP) from the
 * loaded ports of both addresses: every port of `from` moves to `to`, unless
 * it is in use or `to` already has that port. The panel refuses the whole
 * change when any row is blocked, so the preview says so before applying.
 */
export function previewIpChange(
  from: readonly Allocation[],
  existingAtTarget: readonly Allocation[],
  to: string,
): IpChangePreview {
  const taken = new Set(existingAtTarget.map((allocation) => allocation.port));
  const rows = from
    .toSorted((a, b) => a.port - b.port)
    .map((allocation): IpChangeRow => {
      if (allocation.server_id !== null || allocation.held_by_server_id !== null) {
        return { kind: "in_use", allocation, to };
      }
      if (taken.has(allocation.port)) return { kind: "conflict", allocation, to };
      return { kind: "move", allocation, to };
    });
  const moves = rows.filter((row) => row.kind === "move").length;
  return { rows, moves, blocked: rows.length - moves };
}
