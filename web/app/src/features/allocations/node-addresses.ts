// TASK-0596 (F2-AO-04): the addresses a port can be created on, as suggestions:
// what the node reports for its interfaces and what an admin added because the
// node cannot know it (a public address behind NAT). Text stays free.
import type { I18n } from "@lingui/core";
import { msg } from "@lingui/core/macro";
import { queryOptions } from "@tanstack/react-query";
import { adminKeys } from "@/features/admin-servers/admin-queries";
import { canonicalIp } from "@/features/allocations/ports";
import type { Suggestion } from "@/features/nodes/suggest-input";
import { api, type Node, unwrap } from "@/lib/api";

type Addresses = Pick<Node, "interface_addresses" | "advertised_ips">;

export function nodeAddressSuggestions(
  node: Addresses,
  i18n: I18n,
  /** Ports per address, when they are known. */
  used?: ReadonlyMap<string, number>,
): Suggestion[] {
  const notes = new Map<string, string>();
  for (const { address, interface: name } of node.interface_addresses ?? []) {
    const ip = canonicalIp(address) ?? address;
    const known = notes.get(ip);
    notes.set(ip, known === undefined ? name : `${known}, ${name}`);
  }
  for (const address of node.advertised_ips ?? []) {
    const ip = canonicalIp(address) ?? address;
    if (!notes.has(ip)) notes.set(ip, i18n._(msg`added by hand`));
  }
  return [...notes].map(([value, note]) => {
    const ports = used?.get(value) ?? 0;
    return {
      value,
      note,
      warning: ports === 0 ? undefined : portsText(i18n, ports),
    };
  });
}

/** "already has 3 ports": the address is in use by the allocations of the node. */
export function portsText(i18n: I18n, ports: number): string {
  const count = new Intl.NumberFormat(i18n.locale).format(ports);
  return ports === 1 ? i18n._(msg`already has 1 port`) : i18n._(msg`already has ${count} ports`);
}

/** The API's page maximum, and a bound for the whole count. */
const PAGE = 500;
const MAX_PORTS = 10_000;

/** How many ports of the node each address has. */
export function portsPerAddressQuery(nodeId: string) {
  return queryOptions({
    queryKey: [...adminKeys.nodeAllocations(nodeId), "per-address"] as const,
    queryFn: async () => {
      const counts = new Map<string, number>();
      let cursor: string | undefined;
      let read = 0;
      do {
        const page = await unwrap(
          api.GET("/api/application/nodes/{node_id}/allocations", {
            params: {
              path: { node_id: nodeId },
              query: { limit: PAGE, ...(cursor !== undefined ? { cursor } : {}) },
            },
          }),
        );
        for (const { ip } of page.data) counts.set(ip, (counts.get(ip) ?? 0) + 1);
        read += page.data.length;
        cursor = page.next_cursor ?? undefined;
      } while (cursor !== undefined && read < MAX_PORTS);
      return counts;
    },
    retry: false,
  });
}
