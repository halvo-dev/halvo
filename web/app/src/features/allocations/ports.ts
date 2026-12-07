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
