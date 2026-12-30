// The rules of a node's name and address in the browser: early feedback only,
// the panel checks every value again (TASK-0704).
import type { Schemas } from "@/lib/api";

/** The contract's bound of a node's name. */
export const NODE_NAME_MAX = 64;

export function isNodeName(name: string): boolean {
  return name !== "" && [...name].length <= NODE_NAME_MAX;
}

export function isNodeUrl(url: string): boolean {
  return /^https?:\/\/[^\s]+$/.test(url);
}

/** Whether both are one address: the panel stores it in lower case and without the slash. */
export function sameNodeUrl(a: string, b: string): boolean {
  const plain = (url: string) => url.toLowerCase().replace(/\/$/, "");
  return plain(a) === plain(b);
}

/**
 * What the check of an address means for the browsers of the users. Only
 * `fine` is saved without a question.
 */
export type AddressVerdict =
  | "fine"
  /** The node answers, but its certificate does not name the host. */
  | "other_name"
  /** The node answers with a certificate that has expired. */
  | "expired"
  /** The node answers with a certificate that is valid only later. */
  | "not_yet_valid"
  | Exclude<Schemas["NodeAddressCheck"]["result"], "node">;

export function addressVerdict(check: Schemas["NodeAddressCheck"], now: number): AddressVerdict {
  if (check.result !== "node") return check.result;
  const certificate = check.certificate;
  if (certificate === undefined) return "fine";
  if (!certificate.names_host) return "other_name";
  if (Date.parse(certificate.expires_at) <= now) return "expired";
  return Date.parse(certificate.valid_from) > now ? "not_yet_valid" : "fine";
}

/** Why browsers ask before they accept a certificate that is fine otherwise. */
export type CertificateNote = "self_signed" | "unknown_authority";

export function certificateNote(check: Schemas["NodeAddressCheck"]): CertificateNote | undefined {
  if (check.certificate === undefined) return undefined;
  if (check.certificate.self_signed) return "self_signed";
  return check.certificate.trusted ? undefined : "unknown_authority";
}

/** The host of an address with its port, for a sentence; the address itself when it has none. */
export function hostOfNodeUrl(url: string): string {
  try {
    return new URL(url).host || url;
  } catch {
    return url;
  }
}
