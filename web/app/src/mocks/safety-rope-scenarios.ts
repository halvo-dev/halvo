// SPEC-0015 D38/D39 (TASK-0456): the `servers` seed with the restore dialog's
// safety rope in each state of the mockup — every backup slot used and a
// bounded comparison (`rope-full`), a node too old for the comparison
// (`rope-old-node`), a failed comparison (`rope-compare-failed`), the way back
// after a safety restore (`rope-restored`), a restore that never started
// because its pre-backup failed (`rope-not-restored`), and "player" with
// read and restore but no create permission (`rope-restore-only`).

import type { Backup, Server } from "@/lib/api";
import { backupId, makeBackup } from "@/mocks/backup-fixtures";
import type { CompareBehaviour } from "@/mocks/backups";

export const ROPE_SCENARIOS = [
  "rope-full",
  "rope-old-node",
  "rope-compare-failed",
  "rope-restored",
  "rope-not-restored",
  "rope-restore-only",
] as const;

export type RopeScenario = (typeof ROPE_SCENARIOS)[number];

const LOBBY = "srv_01jd0000000000000000000001";

interface Seed {
  servers: Server[];
  backups: { backups: Record<string, Backup[]>; compare: CompareBehaviour };
  core: { subusers: Record<string, { user_id: string; permissions: string[] }[]> };
}

/** Changes the `servers` (or, for `rope-restore-only`, the `subuser`) seed in place. */
export function applyRopeScenario(scenario: RopeScenario, seed: Seed): void {
  const lobby = seed.servers.find((server) => server.id === LOBBY);
  const backups = seed.backups.backups[LOBBY] ?? [];
  if (lobby === undefined) return;
  switch (scenario) {
    case "rope-full":
      // Six of the seed's backups count; with a limit of six no slot is free.
      lobby.backup_limit = 6;
      seed.backups.compare = "incomplete";
      return;
    case "rope-old-node":
      seed.backups.compare = "unavailable";
      return;
    case "rope-compare-failed":
      seed.backups.compare = "failed";
      return;
    case "rope-restore-only": {
      const player = seed.core.subusers[LOBBY]?.find(
        (sub) => sub.user_id === "usr_01jd0000000000000000000002",
      );
      if (player !== undefined) {
        player.permissions = ["server.backups.read", "server.backups.restore"];
      }
      return;
    }
    case "rope-restored":
    case "rope-not-restored": {
      const failed = scenario === "rope-not-restored";
      const at = new Date(Date.now() - 25 * 60_000).toISOString();
      const pre = makeBackup({
        id: backupId(8),
        name: `Before restore ${at.slice(0, 19)}Z`,
        created_at: at,
        started_at: at,
        finished_at: at,
        total_bytes: 1_288_490_189,
        pre_restore_of: backupId(1),
        ...(failed
          ? {
              state: "failed" as const,
              error_type: "urn:halvo:problem:backup_storage_limit",
              total_bytes: null,
              bytes_added: null,
              files: null,
              snapshot_id: null,
            }
          : {}),
      });
      backups.unshift(pre);
      lobby.restore_state = null;
      lobby.restore_progress = null;
      lobby.restore_result = {
        id: "rst_01jd0000000000000000000002",
        server_id: LOBBY,
        backup_id: backupId(1),
        mode: "replace",
        state: failed ? "failed" : "succeeded",
        phase_reached: failed ? null : "done",
        error_type: failed ? "urn:halvo:problem:backup_storage_limit" : null,
        created_at: at,
        skipped_absolute_symlinks: failed ? null : 0,
        skipped_sample: failed ? null : [],
        pre_backup_id: pre.id,
      };
      return;
    }
  }
}
