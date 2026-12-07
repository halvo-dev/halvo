// SPEC-0006 fixtures (TASK-0058), typed from the generated client. Names are
// deliberately long and German in places to exercise wrapping (AC-30).
import type {
  BackupDownloadGrant,
  BackupTarget,
  RecoveryStatus,
  SuspiciousSnapshot,
} from "@/features/backups/backup-model";
import type { AdminBackup, Backup, Restore, Schemas } from "@/lib/api";

type BackupComparisonResult = Schemas["BackupComparisonResult"];

export const LOBBY_ID = "srv_01jd0000000000000000000001";
export const NODE_ID = "node_01jd0000000000000000000001";

export function backupId(n: number): string {
  return `bkp_01jd${String(n).padStart(22, "0")}`;
}

export function makeBackup(overrides: Partial<Backup> = {}): Backup {
  return {
    id: backupId(1),
    server_id: LOBBY_ID,
    name: "Before the 1.21 update",
    state: "succeeded",
    error_type: null,
    locked: false,
    scheduled: false,
    ignored: [],
    bytes_added: 52_428_800,
    total_bytes: 1_073_741_824,
    files: 12_408,
    snapshot_id: "4f1c2a9be0d34f7c8e6a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60",
    incomplete: false,
    unreadable_files: null,
    attempts: 1,
    target_kind: "gateway_disk",
    created_at: "2026-11-23T08:00:00Z",
    started_at: "2026-11-23T08:00:02Z",
    finished_at: "2026-11-23T08:03:10Z",
    deletion_state: null,
    progress: null,
    ...overrides,
  };
}

export function makeRestore(overrides: Partial<Restore> = {}): Restore {
  return {
    id: "rst_01jd0000000000000000000001",
    server_id: LOBBY_ID,
    backup_id: backupId(1),
    mode: "merge",
    state: "succeeded",
    phase_reached: "done",
    error_type: null,
    created_at: "2026-11-23T09:00:00Z",
    skipped_absolute_symlinks: null,
    skipped_sample: null,
    ...overrides,
  };
}

/**
 * `n` skipped-symlink sample paths (D112) of up to 256 bytes each, without
 * spaces or hyphens, so the browser cannot break them on its own.
 */
export function skippedSample(n: number): string[] {
  return Array.from({ length: n }, (_, index) =>
    `plugins/Weltverwaltungserweiterung${index + 1}/daten/${"verknuepfungsverzeichnis".repeat(10)}/link${index + 1}`.slice(
      0,
      256,
    ),
  );
}

export function makeAdminBackup(overrides: Partial<AdminBackup> = {}): AdminBackup {
  const { progress: _progress, ...backup } = makeBackup();
  return {
    ...backup,
    repository_id: "brp_01jd0000000000000000000001",
    origin_server_id: LOBBY_ID,
    origin_server_name: "Lobby",
    orphaned: false,
    node_id: NODE_ID,
    ...overrides,
  };
}

export function makeBackupTarget(overrides: Partial<BackupTarget> = {}): BackupTarget {
  return {
    id: "bkt_01jd0000000000000000000001",
    name: "Gateway disk",
    kind: "gateway_disk",
    root: "/var/lib/halvo/backups",
    s3: null,
    gateway_url: "https://panel.example.com:8444",
    gateway_ca_fingerprint: null,
    allow_private_network: false,
    is_default: true,
    node_ids: [],
    repository_count: 2,
    protected: true,
    max_bytes: 536_870_912_000,
    min_free_bytes: null,
    used_bytes: 21_474_836_480,
    used_measured_at: "2026-11-23T09:00:00Z",
    created_at: "2026-11-22T12:00:00Z",
    ...overrides,
  };
}

export function makeSuspicious(overrides: Partial<SuspiciousSnapshot> = {}): SuspiciousSnapshot {
  return {
    id: 1,
    kind: "snapshot",
    repository_id: "brp_01jd0000000000000000000001",
    snapshot_id: "9a8b7c6d5e4f30211203f4e5d6c7b8a99a8b7c6d5e4f30211203f4e5d6c7b8a9",
    path: null,
    bytes: null,
    time: "2026-11-20T03:00:00Z",
    tags: ["halvo:server=srv_01jd0000000000000000000001", "<img src=x onerror=alert(1)>"],
    first_seen_at: "2026-11-23T09:05:00Z",
    reviewed: false,
    ...overrides,
  };
}

export function makeRecoveryStatus(overrides: Partial<RecoveryStatus> = {}): RecoveryStatus {
  return {
    configured: true,
    fingerprint: "hrk1-7q3m-x2p9-c4vd",
    repositories_without_recovery: 0,
    rotation: null,
    ...overrides,
  };
}

export function makeRotation(
  overrides: Partial<Schemas["RecoveryRotation"]> = {},
): Schemas["RecoveryRotation"] {
  return {
    state: "running",
    old_fingerprint: "hrk1-7q3m-x2p9-c4vd",
    new_fingerprint: "hrk1-b8kd-2mzt-q0wa",
    done: 1,
    failed: 0,
    repositories: [
      { repository_id: "brp_01jd0000000000000000000001", state: "done", opens_with: ["new"] },
      {
        repository_id: "brp_01jd0000000000000000000002",
        state: "verified",
        opens_with: ["old", "new"],
      },
      { repository_id: "brp_01jd0000000000000000000003", state: "started", opens_with: ["old"] },
    ],
    next_cursor: null,
    ...overrides,
  };
}

export function makeGrant(overrides: Partial<BackupDownloadGrant> = {}): BackupDownloadGrant {
  return {
    download_id: "bdl_01jd0000000000000000000001",
    state: "preparing",
    url: null,
    token: null,
    expires_at: new Date(Date.now() + 600_000).toISOString(),
    error_type: null,
    ...overrides,
  };
}

/** Every state of AC-28 on one server, newest first. */
export function backupStates(): Backup[] {
  return [
    makeBackup({
      id: backupId(7),
      name: "Läuft gerade: Sicherung der Hauptwelt mit sehr langem Namen vor dem großen Umbau",
      state: "running",
      bytes_added: null,
      total_bytes: null,
      files: null,
      snapshot_id: null,
      finished_at: null,
      created_at: "2026-11-23T09:58:00Z",
      progress: {
        operation_id: backupId(7),
        bytes_done: 314_572_800,
        bytes_total: 1_048_576_000,
        permille: 300,
        updated_at: "2026-11-23T09:59:58Z",
      },
    }),
    makeBackup({
      id: backupId(6),
      name: "Before the weekend event",
      state: "pending",
      bytes_added: null,
      total_bytes: null,
      files: null,
      snapshot_id: null,
      started_at: null,
      finished_at: null,
      created_at: "2026-11-23T09:59:00Z",
    }),
    makeBackup({
      id: backupId(5),
      name: "After a node restart",
      state: "uncertain",
      attempts: 2,
      bytes_added: null,
      total_bytes: null,
      files: null,
      snapshot_id: null,
      finished_at: null,
    }),
    makeBackup({
      id: backupId(4),
      name: "Nightly",
      state: "failed",
      error_type: "urn:halvo:problem:backup_storage_limit",
      bytes_added: null,
      total_bytes: null,
      files: null,
      snapshot_id: null,
      scheduled: true,
    }),
    makeBackup({
      id: backupId(3),
      name: "With unreadable files",
      incomplete: true,
      unreadable_files: 3,
      ignored: ["logs/", "*.tmp", "<b>not html</b>"],
    }),
    makeBackup({ id: backupId(2), name: "Locked release", locked: true }),
    makeBackup(),
  ];
}

/**
 * SPEC-0015 D38 (TASK-0456): a comparison of "Before the 1.21 update" with the
 * live tree: a world that changed, a newer log folder, a changed and a later
 * plugin. `complete: false` is the bounded scan of a very large tree.
 */
export function makeComparisonResult(
  overrides: Partial<BackupComparisonResult> = {},
): BackupComparisonResult {
  return {
    complete: true,
    only_in_backup: 12,
    only_in_current: 87,
    changed: 1_209,
    type_changed: 1,
    backup_bytes: 3_113_851_290,
    current_bytes: 3_650_722_201,
    top_level: [
      {
        name: "world",
        directory: true,
        only_in_backup: 10,
        only_in_current: 24,
        changed: 1_204,
        type_changed: 0,
        backup_bytes: 3_113_851_290,
        current_bytes: 3_650_722_201,
      },
      {
        name: "plugins",
        directory: true,
        only_in_backup: 2,
        only_in_current: 3,
        changed: 3,
        type_changed: 1,
        backup_bytes: 48_234_496,
        current_bytes: 61_865_984,
      },
      {
        name: "logs",
        directory: true,
        only_in_backup: 0,
        only_in_current: 60,
        changed: 0,
        type_changed: 0,
        backup_bytes: 0,
        current_bytes: 5_242_880,
      },
      {
        name: "server.properties",
        directory: false,
        only_in_backup: 0,
        only_in_current: 0,
        changed: 1,
        type_changed: 0,
        backup_bytes: 1_402,
        current_bytes: 1_431,
      },
      {
        name: "eula.txt",
        directory: false,
        only_in_backup: 0,
        only_in_current: 0,
        changed: 0,
        type_changed: 0,
        backup_bytes: 158,
        current_bytes: 158,
      },
    ],
    jars_only_in_backup: [],
    jars_only_in_current: ["Geyser-Spigot.jar"],
    jars_changed: ["EssentialsX.jar"],
    ...overrides,
  };
}
