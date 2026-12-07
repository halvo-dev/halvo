// Pure helpers for the SPEC-0004 resource views (TASK-0034). Nothing here
// computes a heap, a JVM profile or an admission: the panel and the daemon own
// those (ADR-0037, D22); the SPA shows `heap_mib` and the reported values.
import type { MigrationStatus, Node, NodeCpuCore, Server } from "@/lib/api";
import { problemCodeFromType } from "@/lib/api";

/** A sample older than this is shown as stale (SPEC-0004 § Behavior 12). */
export const STALE_AFTER_MS = 90_000;
/** The daemon sends a resource report every 30 s (D15); the pages refresh at the same pace. */
export const RESOURCE_POLL_MS = 30_000;

const MIB = 1024 * 1024;

export function mibToBytes(mib: number): number {
  return mib * MIB;
}

/** Whether a sample taken at `sampledAt` is older than STALE_AFTER_MS at `now`. */
export function isStale(sampledAt: string, now: number): boolean {
  const at = Date.parse(sampledAt);
  if (Number.isNaN(at)) return true;
  return now - at > STALE_AFTER_MS;
}

/** A number with at most `digits` fraction digits in the user's locale. */
export function formatNumber(value: number, locale: string, digits = 0): string {
  return new Intl.NumberFormat(locale, { maximumFractionDigits: digits }).format(value);
}

/** "42 %" / "42 %" with the locale's spacing rules. */
export function formatPercent(value: number, locale: string, digits = 1): string {
  return new Intl.NumberFormat(locale, {
    style: "percent",
    maximumFractionDigits: digits,
  }).format(value / 100);
}

/** The catalog code of a nullable problem type URI. */
export function problemCode(type: string | null | undefined): string | undefined {
  return type === null || type === undefined ? undefined : problemCodeFromType(type);
}

/** Cores of the node no server holds as desired or running (§ Behavior 8.3). */
export function freeCores(node: Pick<Node, "cpu_cores">): NodeCpuCore[] {
  return (node.cpu_cores ?? []).filter((core) => core.server_id === null);
}

/** Whether a pending or uncertain resource update fences the server (D55). */
export function isUpdateOpen(server: Pick<Server, "pending_resource_update">): boolean {
  const state = server.pending_resource_update?.state;
  return state === "pending" || state === "uncertain";
}

/** Migration phases that are finished (no progress bar). */
export function isMigrationFinished(status: Pick<MigrationStatus, "phase">): boolean {
  return status.phase === "done" || status.phase === "failed";
}

/** A share 0–100 of `part` in `whole`, clamped, for bars; 0 for an unknown or zero whole. */
export function share(part: number | null | undefined, whole: number | null | undefined): number {
  if (part === null || part === undefined || whole === null || whole === undefined || whole <= 0) {
    return 0;
  }
  return Math.min(100, Math.max(0, (part / whole) * 100));
}

/**
 * The effective command line as one copyable line. Elements stay separate
 * values in the UI; for the clipboard, an element with whitespace, quotes or
 * shell metacharacters is single-quoted so the boundaries survive a paste.
 * The text is never interpreted (T-B07).
 */
export function argvToLine(argv: readonly string[]): string {
  return argv
    .map((arg) =>
      arg !== "" && /^[A-Za-z0-9_@%+=:,./-]+$/.test(arg)
        ? arg
        : `'${arg.replaceAll("'", "'\\''")}'`,
    )
    .join(" ");
}

/** Whether a desired value differs from the one the running container applied (D54). */
export function differs<T>(desired: T, applied: T | null | undefined): boolean {
  return applied !== null && applied !== undefined && applied !== desired;
}

/** The env name the Velocity backend picker fills (SPEC-0004 D12). */
export const BACKEND_ADDRESS_ENV = "BACKEND_ADDRESS";

/** JVM extra flags: `^-(X|D)[^\s]+$`, 2–256 bytes, at most 32 (D23). The panel decides the rest. */
export const JVM_EXTRA_FLAGS_MAX = 32;
export const JVM_EXTRA_FLAG_PATTERN = /^-(X|D)\S+$/;

export type ExtraFlagsProblem =
  | { kind: "too_many" }
  | { kind: "pattern"; line: number }
  | { kind: "length"; line: number };

/** Splits the textarea (one flag per line) and checks the shape only. */
export function parseExtraFlags(text: string): { flags: string[]; problem?: ExtraFlagsProblem } {
  const flags = text
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "");
  if (flags.length > JVM_EXTRA_FLAGS_MAX) return { flags, problem: { kind: "too_many" } };
  const encoder = new TextEncoder();
  for (const [index, flag] of flags.entries()) {
    const bytes = encoder.encode(flag).length;
    if (bytes < 2 || bytes > 256) return { flags, problem: { kind: "length", line: index + 1 } };
    if (!JVM_EXTRA_FLAG_PATTERN.test(flag)) {
      return { flags, problem: { kind: "pattern", line: index + 1 } };
    }
  }
  return { flags };
}
