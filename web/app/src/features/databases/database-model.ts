// Shared, UI-free rules of the SPEC-0007 database pages (TASK-0065): query
// keys, which states keep polling (D18, D53), the client-side form bounds of
// D16/D46 and the connection details. The panel decides every rule again
// (S-01, S-12); these checks only give early feedback.
import type { Schemas } from "@/lib/api";

export type Database = Schemas["Database"];
export type DatabaseState = Schemas["DatabaseState"];
export type DatabaseOperation = Schemas["DatabaseOperation"];
export type DatabaseHost = Schemas["DatabaseHost"];
export type DatabaseTLSMode = Schemas["DatabaseTLSMode"];
export type DatabaseContainerAccess = Schemas["DatabaseContainerAccess"];
export type DatabaseHostTestResult = Schemas["DatabaseHostTestResult"];
export type OrphanedDatabase = Schemas["OrphanedDatabase"];

/** D16: name 1–48 of [a-z0-9_]; max_connections 0–1 000 (0 = host default). */
export const DATABASE_NAME = /^[a-z0-9_]{1,48}$/;
export const MAX_CONNECTIONS_MAX = 1000;
/** D16: remote ≤ 255 of [0-9a-zA-Z.%:_/-]. */
export const REMOTE_MAX = 255;
const REMOTE_CHARS = /^[0-9a-zA-Z.%:_/-]+$/;
/** Behavior § 3: database_limit 0–100. */
export const DATABASE_LIMIT_MAX = 100;
/** DatabaseHost names and other admin labels (the contract's 191-character bound). */
export const HOST_NAME_MAX = 191;
/** D15: at most 16 container access entries. */
export const CONTAINER_ACCESS_MAX = 16;
export const PORT_MIN = 1;
export const PORT_MAX = 65_535;
export const DATABASE_POLL_MS = 2_000;
export const ADMIN_PAGE_SIZE = 50;

export const TLS_MODES: readonly DatabaseTLSMode[] = [
  "verify_identity",
  "verify_ca",
  "required",
  "disabled",
];

export const databaseKeys = {
  all: ["databases"] as const,
  server: (serverId: string) => [...databaseKeys.all, "server", serverId] as const,
  adminServer: (serverId: string) => [...databaseKeys.all, "admin-server", serverId] as const,
  operation: (scope: "client" | "admin", serverId: string, operationId: string) =>
    [...databaseKeys.all, "operation", scope, serverId, operationId] as const,
  hosts: () => [...databaseKeys.all, "hosts"] as const,
  orphaned: () => [...databaseKeys.all, "orphaned"] as const,
};

/** States the panel is still working on: poll until they settle (D18). */
export function isDatabaseSettling(state: DatabaseState): boolean {
  return state === "creating" || state === "rotating" || state === "deleting";
}

export function isOperationOpen(operation: Pick<DatabaseOperation, "state">): boolean {
  return (
    operation.state === "pending" || operation.state === "running" || operation.state === "unknown"
  );
}

/**
 * D46, early feedback only: a lone `%`, an IP literal, IPv4 with a netmask or
 * an IPv4 CIDR. Hostnames and other wildcards are refused; the panel decides
 * (CIDR needs MySQL ≥ 8.0.23).
 */
export function checkRemote(remote: string): boolean {
  if (remote === "%") return true;
  if (remote.length > REMOTE_MAX || !REMOTE_CHARS.test(remote)) return false;
  if (remote.includes("%")) return false;
  const ipv4 = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/;
  const isIpv4 = (value: string) =>
    ipv4.test(value) && value.split(".").every((part) => Number(part) <= 255);
  if (isIpv4(remote)) return true;
  const [address, mask, extra] = remote.split("/");
  if (extra === undefined && address !== undefined && mask !== undefined && isIpv4(address)) {
    if (isIpv4(mask)) return true;
    if (/^\d{1,2}$/.test(mask) && Number(mask) <= 32) return true;
    return false;
  }
  // IPv6 literal: hex groups and colons (the panel parses it exactly).
  return remote.includes(":") && /^[0-9a-fA-F:.]+$/.test(remote);
}

/** A whole number in [min, max], else undefined. */
export function parseWhole(raw: string, min: number, max: number): number | undefined {
  const trimmed = raw.trim();
  if (!/^\d+$/.test(trimmed)) return undefined;
  const value = Number(trimmed);
  return value >= min && value <= max ? value : undefined;
}

/** `host:port`, with brackets around an IPv6 address. */
export function hostPort(host: string, port: number): string {
  return host.includes(":") && !host.startsWith("[") ? `[${host}]:${port}` : `${host}:${port}`;
}

/** The JDBC URL most game plugins ask for (no password in it, S-13). */
export function jdbcUrl(database: Pick<Database, "host_address" | "port" | "schema">): string {
  return `jdbc:mysql://${hostPort(database.host_address, database.port)}/${database.schema}`;
}
