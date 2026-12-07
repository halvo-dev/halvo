// SPEC-0015 D38/D39 (TASK-0456, W6 "Sicherungsseil"): UI-free rules of the
// restore dialog's safety rope and its "what changes" comparison. The panel
// decides every rule again (S-01); these only choose what the dialog offers.
import { queryOptions } from "@tanstack/react-query";
import { BACKUP_POLL_MS, backupKeys, countsTowardLimit } from "@/features/backups/backup-model";
import { ApiError, api, type Backup, type Schemas, type Server, unwrap } from "@/lib/api";

export type BackupComparison = Schemas["BackupComparison"];
export type BackupComparisonResult = Schemas["BackupComparisonResult"];
export type RestoreMode = Schemas["BackupRestoreMode"];

export const FEATURE_UNAVAILABLE = "urn:halvo:problem:feature_unavailable";

export const comparisonKey = (serverId: string, backupId: string) =>
  [...backupKeys.server(serverId), "comparison", backupId] as const;

/**
 * D38: the latest comparison of a backup started within 15 minutes, or null
 * when there is none (404). Polls while it is pending.
 */
export function comparisonQueryOptions(serverId: string, backupId: string, enabled: boolean) {
  return queryOptions({
    queryKey: comparisonKey(serverId, backupId),
    queryFn: async ({ signal }): Promise<BackupComparison | null> => {
      try {
        return await unwrap(
          api.GET("/api/client/servers/{server_id}/backups/{backup_id}/comparison", {
            params: { path: { server_id: serverId, backup_id: backupId } },
            signal,
          }),
        );
      } catch (failure) {
        if (failure instanceof ApiError && failure.status === 404) return null;
        throw failure;
      }
    },
    enabled,
    retry: false,
    // The live tree changes: a result is read again each time the dialog opens.
    staleTime: 0,
    gcTime: 0,
    refetchInterval: (query) => (query.state.data?.state === "pending" ? BACKUP_POLL_MS : false),
  });
}

/** Whether a comparison failed (or was refused) because the node's daemon predates D38. */
export function isFeatureUnavailable(
  comparison: Pick<BackupComparison, "state" | "error_type"> | null | undefined,
  startFailure: unknown,
): boolean {
  if (startFailure instanceof ApiError && startFailure.code === "feature_unavailable") return true;
  return comparison?.state === "failed" && comparison.error_type === FEATURE_UNAVAILABLE;
}

/** Whether the comparison found no difference at all. */
export function isUnchanged(result: BackupComparisonResult): boolean {
  return (
    result.changed === 0 &&
    result.only_in_backup === 0 &&
    result.only_in_current === 0 &&
    result.jars_changed.length === 0 &&
    result.jars_only_in_backup.length === 0 &&
    result.jars_only_in_current.length === 0
  );
}

/** Top-level rows that differ, largest change first (stable for equal counts). */
export function changedRows(result: BackupComparisonResult): BackupComparisonResult["top_level"] {
  const weight = (row: BackupComparisonResult["top_level"][number]) =>
    row.changed + row.only_in_backup + row.only_in_current;
  return result.top_level
    .map((row, index) => ({ row, index }))
    .filter(({ row }) => weight(row) > 0)
    .sort((a, b) => weight(b.row) - weight(a.row) || a.index - b.index)
    .map(({ row }) => row);
}

/**
 * Whether the dialog can offer the safety rope (D39) and why not. The rope
 * needs server.backups.create and a free backup slot; after a failed restore
 * the panel refuses it (TASK-0452: recovery uses the plain restore).
 */
export type Rope =
  | { kind: "available"; usedAfter: number; limit: number | undefined; estimate: number | null }
  | { kind: "no-permission" }
  | { kind: "off" }
  | { kind: "full"; limit: number }
  | { kind: "recovering" };

export function ropeFor(
  server: Pick<Server, "backup_limit" | "restore_state">,
  backups: readonly Backup[],
  canCreate: boolean,
): Rope {
  if (!canCreate) return { kind: "no-permission" };
  if (server.restore_state === "failed") return { kind: "recovering" };
  const limit = server.backup_limit;
  if (limit === 0) return { kind: "off" };
  const used = backups.filter(countsTowardLimit).length;
  if (limit !== undefined && used >= limit) return { kind: "full", limit };
  return { kind: "available", usedAfter: used + 1, limit, estimate: latestSize(backups) };
}

/** The size of the newest finished backup: the best estimate of the pre-backup's size. */
function latestSize(backups: readonly Backup[]): number | null {
  let newest: Backup | undefined;
  for (const backup of backups) {
    if (backup.state !== "succeeded" || backup.total_bytes === null) continue;
    if (newest === undefined || backup.created_at > newest.created_at) newest = backup;
  }
  return newest?.total_bytes ?? null;
}

/** Whole days, hours or minutes between two moments, for the rope's "12 days back". */
export function spanBetween(
  from: number,
  to: number,
): { value: number; unit: "day" | "hour" | "minute" } {
  const minutes = Math.max(0, Math.floor((to - from) / 60_000));
  if (minutes >= 24 * 60) return { value: Math.floor(minutes / (24 * 60)), unit: "day" };
  if (minutes >= 60) return { value: Math.floor(minutes / 60), unit: "hour" };
  return { value: minutes, unit: "minute" };
}

/**
 * What a safety restore (Restore.pre_backup_id set) means for the backups
 * page: the way back after success, or why nothing was restored (D39: an
 * unusable pre-backup never starts the restore).
 */
export type SafetyOutcome =
  | { kind: "restored"; restored: Backup | undefined; pre: Backup }
  | { kind: "not-restored"; pre: Backup | undefined; errorType: string | null }
  | { kind: "none" };

export function safetyOutcome(
  server: Pick<Server, "restore_state" | "restore_result">,
  backups: readonly Backup[],
): SafetyOutcome {
  const result = server.restore_result;
  const preId = result?.pre_backup_id;
  if (result === null || result === undefined || preId === null || preId === undefined) {
    return { kind: "none" };
  }
  // While a restore is pending, running or failed the restore banner speaks.
  if (server.restore_state !== null && server.restore_state !== undefined) return { kind: "none" };
  const pre = backups.find((backup) => backup.id === preId);
  if (result.state === "succeeded") {
    if (pre === undefined || pre.state !== "succeeded" || pre.deletion_state !== null) {
      return { kind: "none" };
    }
    return {
      kind: "restored",
      restored: backups.find((backup) => backup.id === result.backup_id),
      pre,
    };
  }
  if (result.state === "failed") return { kind: "not-restored", pre, errorType: result.error_type };
  return { kind: "none" };
}

const DISMISSED_KEY = "halvo.safety-restore.dismissed";

/** The restore whose outcome the person dismissed; storage may be unavailable. */
export function dismissedRestore(): string | null {
  try {
    return window.localStorage.getItem(DISMISSED_KEY);
  } catch {
    return null;
  }
}

export function dismissRestore(id: string): void {
  try {
    window.localStorage.setItem(DISMISSED_KEY, id);
  } catch {
    // Without storage the outcome hides until the next page load only.
  }
}
