// Shared, UI-free rules of the SPEC-0006 backup pages (TASK-0058): query keys,
// which states keep polling (D98), the client-side limits of D17 and the
// conversions of the admin forms. The panel decides every rule again (S-01).
import { type AdminBackup, type Backup, problemCodeFromType, type Schemas } from "@/lib/api";

export type BackupDownloadGrant = Schemas["BackupDownloadGrant"];
export type BackupTarget = Schemas["BackupTarget"];
export type BackupTargetKind = Schemas["BackupTargetKind"];
export type SuspiciousSnapshot = Schemas["SuspiciousSnapshot"];
export type RecoveryStatus = Schemas["RecoveryStatus"];
export type BackupOperationProgress = Schemas["BackupOperationProgress"];

/** D17: name 1–191 characters, at most 1 000 ignore patterns of at most 512 bytes. */
export const BACKUP_NAME_MAX = 191;
export const IGNORE_PATTERNS_MAX = 1000;
export const IGNORE_PATTERN_BYTES_MAX = 512;
/** Polling interval while a backup, a deletion or a restore is in flight (D98). */
export const BACKUP_POLL_MS = 2_000;
export const ADMIN_PAGE_SIZE = 50;
export const GIB = 1024 ** 3;

export const backupKeys = {
  all: ["backups"] as const,
  server: (serverId: string) => [...backupKeys.all, "server", serverId] as const,
  admin: () => [...backupKeys.all, "admin"] as const,
  adminList: (filters: AdminBackupFilters) => [...backupKeys.admin(), "list", filters] as const,
  targets: () => [...backupKeys.all, "targets"] as const,
  suspicious: (filters: SuspiciousFilters) => [...backupKeys.all, "suspicious", filters] as const,
  recovery: () => [...backupKeys.all, "recovery"] as const,
  description: (backupId: string) => [...backupKeys.all, "description", backupId] as const,
};

export interface AdminBackupFilters {
  server_id?: string;
  node_id?: string;
  target_id?: string;
  state?: Backup["state"];
  orphaned?: boolean;
}

export interface SuspiciousFilters {
  kind?: SuspiciousSnapshot["kind"];
  node_id?: string;
}

/** Whether the backup is still changing, so the list keeps polling (D98). */
export function isBackupSettling(backup: Pick<Backup, "state" | "deletion_state">): boolean {
  if (backup.state === "pending" || backup.state === "running" || backup.state === "uncertain") {
    return true;
  }
  // D89: a failed forget is retried automatically, so the row keeps changing too.
  return backup.deletion_state !== null;
}

/**
 * v1 has no cancel (coordinator decision after TASK-0052, superseding the
 * cancel wording of D69): a pending, running or uncertain backup cannot be
 * deleted until its attempt is terminal; the panel answers 409 backup_busy.
 */
export function isBackupActive(backup: Pick<Backup, "state">): boolean {
  return backup.state === "pending" || backup.state === "running" || backup.state === "uncertain";
}

/** The catalog code of a backup's or grant's `error_type`, if any. */
export function errorCode(errorType: string | null | undefined): string | undefined {
  return errorType === null || errorType === undefined ? undefined : problemCodeFromType(errorType);
}

/** One ignore pattern per line; blank lines are dropped (D22 `.halvoignore` syntax). */
export function parseIgnored(text: string): string[] {
  return text
    .split(/\r?\n/)
    .map((line) => line.trimEnd())
    .filter((line) => line.trim() !== "");
}

export type IgnoredProblem =
  | { kind: "too_many"; count: number }
  | { kind: "too_long"; line: number }
  | undefined;

export function checkIgnored(patterns: readonly string[]): IgnoredProblem {
  if (patterns.length > IGNORE_PATTERNS_MAX) return { kind: "too_many", count: patterns.length };
  const encoder = new TextEncoder();
  const index = patterns.findIndex(
    (pattern) => encoder.encode(pattern).length > IGNORE_PATTERN_BYTES_MAX,
  );
  return index === -1 ? undefined : { kind: "too_long", line: index + 1 };
}

/** Characters as the panel counts them (code points), not UTF-16 units. */
export function nameLength(name: string): number {
  return [...name].length;
}

/** A download grant may be used only while now < expires_at (D82). */
export function isGrantUsable(
  grant: Pick<BackupDownloadGrant, "state" | "expires_at">,
  now: number,
) {
  return grant.state === "ready" && Date.parse(grant.expires_at) > now;
}

/**
 * Whether a backup takes a slot of its server's limit. The panel decides it by
 * the rule it refuses a new backup with (D89): a rotated backup whose deletion
 * failed takes none, which its other fields do not tell. An older panel sends
 * no answer; there every backup that did not fail counts.
 */
export function countsTowardLimit(backup: Pick<Backup, "state" | "counts_toward_limit">): boolean {
  return backup.counts_toward_limit ?? backup.state !== "failed";
}

/** Whether an admin may force-fail it at all (D84; the panel still needs proof). */
export function canForceFail(backup: Pick<AdminBackup, "state">): boolean {
  return backup.state === "pending" || backup.state === "running" || backup.state === "uncertain";
}

/** Whole GiB from a form field: "" → null (not set), otherwise a non-negative integer or NaN. */
export function parseGib(raw: string): number | null {
  const trimmed = raw.trim();
  if (trimmed === "") return null;
  const value = Number(trimmed);
  return Number.isInteger(value) && value >= 0 ? value : Number.NaN;
}

/**
 * Bytes as GiB for a form field ("" for null), with the fraction a stored
 * value has (1342177280 → "1.25"). Forms compare the field with this text and
 * send a budget only when it changed, so a stored byte value is never rounded.
 */
export function bytesToGibField(bytes: number | null | undefined): string {
  if (bytes === null || bytes === undefined) return "";
  return String(Number((bytes / GIB).toFixed(6)));
}

/** Short form of a restic snapshot ID (8 hex, like restic prints it). */
export function shortSnapshotId(id: string): string {
  return id.slice(0, 8);
}

/** Why "delete all" is refused as a whole: the backups in the way, with the reason. */
export interface DeletionBlocker {
  backup: Backup;
  reason: "locked" | "busy";
}

/**
 * TASK-0549: one locked or unfinished backup refuses the whole batch. The
 * panel's answer does not name it, so the page reads it from the list.
 */
export function deletionBlockers(backups: readonly Backup[]): DeletionBlocker[] {
  return backups
    .filter((backup) => backup.deletion_state === null)
    .flatMap((backup): DeletionBlocker[] => {
      if (isBackupActive(backup)) return [{ backup, reason: "busy" }];
      return backup.locked ? [{ backup, reason: "locked" }] : [];
    });
}
