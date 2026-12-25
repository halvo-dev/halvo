// TASK-0593 (F2-AO-01, F2-FS-05, F2-FS-08..10): the client-side bounds of the
// node fields TASK-0509 froze in NodeSettingsUpdate. Early feedback only; the
// panel checks every value again.
import { canonicalIp } from "@/features/allocations/ports";
import type { Node, NodeSettings } from "@/lib/api";

export const DESCRIPTION_MAX = 500;
export const SFTP_ALIAS_MAX = 253;
export const UPLOAD_LIMIT_MAX_MIB = 1_048_576;
export const SFTP_SESSIONS_MIN = 1;
export const SFTP_SESSIONS_MAX = 128;
export const SFTP_PREAUTH_MIN = 1;
export const SFTP_PREAUTH_MAX = 256;

/** The contract defaults of the four NodeLink v1.12 overrides. */
export const SFTP_DEFAULTS = {
  upload_limit_mib: 0,
  sftp_max_sessions_per_user_server: 4,
  sftp_max_authenticating_connections_per_ip: 8,
  sftp_key_only: false,
} as const;

export type SftpField = keyof typeof SFTP_DEFAULTS;

/** C0 and C1 control characters (the contract pattern ^[^\x00-\x1f\x7f-\x9f]*$). */
export function hasControlCharacters(text: string): boolean {
  for (const char of text) {
    const code = char.codePointAt(0) ?? 0;
    if (code <= 0x1f || (code >= 0x7f && code <= 0x9f)) return true;
  }
  return false;
}

/** A description of at most 500 characters without control characters. */
export function checkDescription(text: string): boolean {
  return [...text].length <= DESCRIPTION_MAX && !hasControlCharacters(text);
}

const LABEL = /^(?!-)[a-z0-9-]{1,63}(?<!-)$/i;

/**
 * A display host name (RFC 1123 labels) or a bare IP literal for the SFTP
 * alias; the empty string means "no alias" and is checked by the caller.
 */
export function checkSftpAlias(text: string): boolean {
  const value = text.trim();
  if (value === "" || value.length > SFTP_ALIAS_MAX || hasControlCharacters(value)) return false;
  if (canonicalIp(value) !== undefined) return true;
  // A dotted quad that is not a valid IPv4 address is no host name either.
  if (/^[\d.]+$/.test(value)) return false;
  return value
    .replace(/\.$/, "")
    .split(".")
    .every((label) => LABEL.test(label));
}

/** The host SFTP clients connect to: the alias, else the host of public_url. */
export function sftpHost(node: Pick<Node, "public_url" | "sftp_alias">): string {
  const alias = node.sftp_alias;
  if (alias !== null && alias !== undefined && alias !== "") return alias;
  try {
    const host = new URL(node.public_url).hostname;
    return host.startsWith("[") ? host.slice(1, -1) : host;
  } catch {
    return node.public_url;
  }
}

export type SftpNumberField = Exclude<SftpField, "sftp_key_only">;

/** The stored value of a numeric SFTP or upload field, or its contract default. */
export function sftpNumber(settings: NodeSettings | undefined, field: SftpNumberField): number {
  return settings?.[field] ?? SFTP_DEFAULTS[field];
}

/** Why the node does not apply a stored override (NodeSettings.unapplied_fields). */
export function unappliedReason(
  settings: NodeSettings | undefined,
  field: SftpField,
): "feature_unavailable" | "node_outdated" | undefined {
  return settings?.unapplied_fields?.find((entry) => entry.field === field)?.reason;
}
