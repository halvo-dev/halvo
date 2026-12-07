// SPEC-0013 D1, D32(2) (TASK-0125): the client-side checks of a node's
// macvlan pool. IPv4 only in v1; the panel validates everything again (and
// knows what the browser cannot: host addresses, port allocations, the
// panel's address).

export interface Ipv4Cidr {
  /** The network address as an unsigned 32-bit number. */
  network: number;
  prefix: number;
}

/** An IPv4 address in dotted-decimal text (no leading zeros) as a number. */
export function parseIpv4(text: string): number | undefined {
  const parts = text.split(".");
  if (parts.length !== 4) return undefined;
  let value = 0;
  for (const part of parts) {
    if (!/^(0|[1-9]\d{0,2})$/.test(part)) return undefined;
    const octet = Number(part);
    if (octet > 255) return undefined;
    value = value * 256 + octet;
  }
  return value;
}

function mask(prefix: number): number {
  return prefix === 0 ? 0 : (0xffffffff << (32 - prefix)) >>> 0;
}

export type CidrProblem = "format" | "not_canonical" | "prefix";

/**
 * An IPv4 CIDR such as 192.168.10.0/24. `not_canonical` when host bits are
 * set (the panel stores the canonical text).
 */
export function parseIpv4Cidr(text: string, minPrefix = 0, maxPrefix = 32): Ipv4Cidr | CidrProblem {
  const match = /^([^/]+)\/(\d{1,2})$/.exec(text);
  if (match === null) return "format";
  const address = parseIpv4(match[1] ?? "");
  const prefix = Number(match[2]);
  if (address === undefined || prefix > 32) return "format";
  if (prefix < minPrefix || prefix > maxPrefix) return "prefix";
  const network = (address & mask(prefix)) >>> 0;
  if (network !== address) return "not_canonical";
  return { network, prefix };
}

export function cidrContains(cidr: Ipv4Cidr, address: number): boolean {
  return (address & mask(cidr.prefix)) >>> 0 === cidr.network;
}

export function formatIpv4(value: number): string {
  return [24, 16, 8, 0].map((shift) => (value >>> shift) & 255).join(".");
}

export interface PoolDraft {
  subnet: string;
  gateway: string;
  ip_range: string;
}

export type PoolField = keyof PoolDraft;

export type PoolProblem =
  | "required"
  | "subnet_format"
  | "subnet_prefix"
  | "subnet_not_canonical"
  | "gateway_format"
  | "gateway_outside_subnet"
  | "gateway_in_range"
  | "range_format"
  | "range_not_canonical"
  | "range_outside_subnet";

/** The problems of a draft per field (D1, MacvlanPool); empty when it may be sent. */
export function validatePool(draft: PoolDraft): Partial<Record<PoolField, PoolProblem>> {
  const problems: Partial<Record<PoolField, PoolProblem>> = {};
  const subnetText = draft.subnet.trim();
  const gatewayText = draft.gateway.trim();
  const rangeText = draft.ip_range.trim();

  let subnet: Ipv4Cidr | undefined;
  if (subnetText === "") problems.subnet = "required";
  else {
    const parsed = parseIpv4Cidr(subnetText, 8, 30);
    if (parsed === "format") problems.subnet = "subnet_format";
    else if (parsed === "prefix") problems.subnet = "subnet_prefix";
    else if (parsed === "not_canonical") problems.subnet = "subnet_not_canonical";
    else subnet = parsed;
  }

  let range: Ipv4Cidr | undefined;
  if (rangeText === "") problems.ip_range = "required";
  else {
    const parsed = parseIpv4Cidr(rangeText);
    if (parsed === "format" || parsed === "prefix") problems.ip_range = "range_format";
    else if (parsed === "not_canonical") problems.ip_range = "range_not_canonical";
    else if (
      subnet !== undefined &&
      (parsed.prefix < subnet.prefix || !cidrContains(subnet, parsed.network))
    ) {
      problems.ip_range = "range_outside_subnet";
    } else range = parsed;
  }

  if (gatewayText === "") problems.gateway = "required";
  else {
    const gateway = parseIpv4(gatewayText);
    if (gateway === undefined) problems.gateway = "gateway_format";
    else if (subnet !== undefined && !cidrContains(subnet, gateway)) {
      problems.gateway = "gateway_outside_subnet";
    } else if (range !== undefined && cidrContains(range, gateway)) {
      problems.gateway = "gateway_in_range";
    }
  }
  return problems;
}

/** The number of addresses of a range the panel uses (at most 65 536, MacvlanPool). */
export function rangeSize(cidr: Ipv4Cidr): number {
  return Math.min(2 ** (32 - cidr.prefix), 65_536);
}
