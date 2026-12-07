// TASK-0290 (P-08): the UI-free rules of the admin backup table: sorting of
// the loaded rows, the summary strip's numbers and the duration of a run.
import { type AdminBackupFilters, isBackupActive } from "@/features/backups/backup-model";
import type { AdminBackup } from "@/lib/api";

export type AdminBackupsSortKey = "created" | "size";
export type AdminBackupsSortDirection = "ascending" | "descending";
export interface AdminBackupsSort {
  key: AdminBackupsSortKey;
  direction: AdminBackupsSortDirection;
}

/** The panel lists the newest first; the table starts the same way. */
export const ADMIN_BACKUPS_DEFAULT_SORT: AdminBackupsSort = {
  key: "created",
  direction: "descending",
};

/** The size a row shows and sorts by: only a finished backup has one. */
export function adminBackupSize(backup: Pick<AdminBackup, "state" | "total_bytes">) {
  return backup.state === "succeeded" ? backup.total_bytes : null;
}

/**
 * Sorts the loaded rows (stable). A row without a size sorts last in both
 * directions, so "largest first" never starts with running backups.
 */
export function sortAdminBackups<T extends AdminBackup>(
  backups: readonly T[],
  sort: AdminBackupsSort,
): T[] {
  const factor = sort.direction === "ascending" ? 1 : -1;
  return backups.toSorted((a, b) => {
    if (sort.key === "created") {
      return factor * (Date.parse(a.created_at) - Date.parse(b.created_at));
    }
    const left = adminBackupSize(a);
    const right = adminBackupSize(b);
    if (left === null || right === null) {
      return left === right ? 0 : left === null ? 1 : -1;
    }
    return factor * (left - right);
  });
}

/** The next sort after activating a column header (MWG sortable-table). */
export function nextAdminBackupsSort(
  current: AdminBackupsSort,
  key: AdminBackupsSortKey,
): AdminBackupsSort {
  if (current.key !== key) return { key, direction: "ascending" };
  return { key, direction: current.direction === "ascending" ? "descending" : "ascending" };
}

export interface AdminBackupsSummary {
  count: number;
  /** Sum of the finished backups' sizes. */
  totalBytes: number;
  /** Waiting, running or without a result yet. */
  active: number;
  failed: number;
  locked: number;
}

export function summarizeAdminBackups(backups: readonly AdminBackup[]): AdminBackupsSummary {
  const summary: AdminBackupsSummary = { count: 0, totalBytes: 0, active: 0, failed: 0, locked: 0 };
  for (const backup of backups) {
    summary.count += 1;
    summary.totalBytes += adminBackupSize(backup) ?? 0;
    if (isBackupActive(backup)) summary.active += 1;
    if (backup.state === "failed") summary.failed += 1;
    if (backup.locked) summary.locked += 1;
  }
  return summary;
}

/** Seconds from start (or creation) to finish; null while it has not finished. */
export function adminBackupDurationSeconds(
  backup: Pick<AdminBackup, "created_at" | "started_at" | "finished_at">,
): number | null {
  if (backup.finished_at === null) return null;
  const start = Date.parse(backup.started_at ?? backup.created_at);
  const end = Date.parse(backup.finished_at);
  if (!Number.isFinite(start) || !Number.isFinite(end) || end < start) return null;
  return Math.round((end - start) / 1000);
}

/** "45 s", "3 min 10 s", "2 h 5 min" with the locale's unit names. */
export function formatAdminBackupDuration(seconds: number, locale: string): string {
  const unit = (value: number, name: "second" | "minute" | "hour") =>
    new Intl.NumberFormat(locale, { style: "unit", unit: name, unitDisplay: "short" }).format(
      value,
    );
  if (seconds < 60) return unit(seconds, "second");
  if (seconds < 3600) {
    const minutes = Math.floor(seconds / 60);
    const rest = seconds % 60;
    return rest === 0
      ? unit(minutes, "minute")
      : `${unit(minutes, "minute")} ${unit(rest, "second")}`;
  }
  const hours = Math.floor(seconds / 3600);
  const minutes = Math.floor((seconds % 3600) / 60);
  return minutes === 0 ? unit(hours, "hour") : `${unit(hours, "hour")} ${unit(minutes, "minute")}`;
}

const FILTER_KEYS: readonly (keyof AdminBackupFilters)[] = [
  "server_id",
  "node_id",
  "target_id",
  "state",
  "orphaned",
];

/** Whether a filter is set; other search parameters of the URL do not count. */
export function hasAdminBackupFilters(filters: AdminBackupFilters): boolean {
  return FILTER_KEYS.some((key) => filters[key] !== undefined);
}

/** Date and the time to the minute: the table's short form of a timestamp. */
export function formatAdminBackupTime(
  iso: string,
  locale: string,
  timeZone: string | undefined,
): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return iso;
  return new Intl.DateTimeFormat(locale, {
    dateStyle: "medium",
    timeStyle: "short",
    ...(timeZone !== undefined ? { timeZone } : {}),
  }).format(date);
}
