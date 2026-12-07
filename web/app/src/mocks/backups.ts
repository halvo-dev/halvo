// The SPEC-0006 part of the MSW-backed preview (TASK-0058): server backups,
// download grants, restores, targets, the global list, suspicious data and the
// recovery status. Typed from the generated client like panel.ts; it follows
// the spec closely enough to drive the UI, not to replace the panel's tests.
import type { HttpHandler } from "msw";
import type {
  BackupDownloadGrant,
  BackupTarget,
  RecoveryStatus,
  SuspiciousSnapshot,
} from "@/features/backups/backup-model";
import type { AdminBackup, Backup, Restore, Schemas, Server } from "@/lib/api";
import {
  backupStates,
  makeAdminBackup,
  makeBackup,
  makeBackupTarget,
  makeComparisonResult,
  makeRecoveryStatus,
  makeRotation,
  makeSuspicious,
  skippedSample,
} from "@/mocks/backup-fixtures";
import { type CoreOpsContext, grantsOf, reachable } from "@/mocks/core-ops";
import { json, onDelete, onGet, onPatch, onPost, onPut, problem } from "@/mocks/http";

export interface BackupMockState {
  backups: Record<string, Backup[]>;
  /** Backups of deleted servers (orphaned). */
  orphans: AdminBackup[];
  targets: BackupTarget[];
  bindings: Record<string, string | null>;
  suspicious: SuspiciousSnapshot[];
  recovery: RecoveryStatus;
  /** GET polls left per download grant until it is ready. */
  grants: Record<string, { grant: BackupDownloadGrant; polls: number }>;
  /** GET polls left per server until a running restore finishes. */
  restoreIn: Record<string, number>;
  /** GET polls left per backup until it settles. */
  settleIn: Record<string, number>;
  /**
   * SPEC-0015 D38 (TASK-0456): the latest comparison per backup with the GET
   * polls left until it settles, and how the node answers: a full or a
   * bounded result, a failure, or a daemon that predates the comparison.
   */
  comparisons: Record<string, { comparison: BackupComparison; polls: number }>;
  compare: CompareBehaviour;
}

type BackupComparison = Schemas["BackupComparison"];
export type CompareBehaviour = "complete" | "incomplete" | "failed" | "unavailable";

const LOBBY = "srv_01jd0000000000000000000001";
const NODE = "node_01jd0000000000000000000001";

/** `withServers`: the `servers` seed; `unset`: no target and no recovery words. */
export function initialBackups(withServers: boolean, unset = false): BackupMockState {
  return {
    backups: withServers ? { [LOBBY]: backupStates() } : {},
    orphans: withServers
      ? [
          {
            ...makeAdminBackup(),
            id: "bkp_01jd0000000000000000000099",
            server_id: null,
            name: "Letzte Sicherung des gelöschten Servers",
            locked: true,
            repository_id: "brp_01jd0000000000000000000009",
            origin_server_id: "srv_01jd0000000000000000000009",
            origin_server_name: "Altes-Hub-Netzwerk-aus-der-Beta-Phase",
            orphaned: true,
            node_id: NODE,
          },
        ]
      : [],
    targets: unset
      ? []
      : [
          makeBackupTarget(),
          makeBackupTarget({
            id: "bkt_01jd0000000000000000000002",
            name: "Lokale Sicherungen auf dem Knoten",
            kind: "node_local",
            root: null,
            gateway_url: null,
            is_default: false,
            protected: false,
            node_ids: [],
            repository_count: 0,
            max_bytes: null,
            used_bytes: null,
            used_measured_at: null,
          }),
          makeBackupTarget({
            id: "bkt_01jd0000000000000000000003",
            name: "S3 Hetzner",
            kind: "gateway_s3",
            root: null,
            s3: {
              endpoint: "https://fsn1.your-objectstorage.com",
              region: "fsn1",
              bucket: "halvo-backups",
              prefix: "prod",
              path_style: false,
              access_key_id: "AKIAEXAMPLE",
              has_secret: true,
            },
            allow_private_network: true,
            is_default: false,
            repository_count: 0,
          }),
        ],
    bindings: {},
    suspicious: withServers
      ? [
          makeSuspicious(),
          makeSuspicious({
            id: 2,
            kind: "path",
            snapshot_id: null,
            path: "brp_01jd0000000000000000000001/../../etc/<script>alert(1)</script>",
            bytes: 4096,
            time: null,
            tags: [],
          }),
        ]
      : [],
    recovery: unset
      ? makeRecoveryStatus({
          configured: false,
          fingerprint: null,
          repositories_without_recovery: 2,
        })
      : makeRecoveryStatus({ repositories_without_recovery: 1, rotation: makeRotation() }),
    grants: {},
    restoreIn: {},
    settleIn: {},
    comparisons: {},
    compare: "complete",
  };
}

function toAdmin(server: Server, backup: Backup): AdminBackup {
  const { progress: _progress, ...rest } = backup;
  return {
    ...rest,
    repository_id: "brp_01jd0000000000000000000001",
    origin_server_id: server.id,
    origin_server_name: server.name,
    orphaned: false,
    node_id: server.node_id,
  };
}

export function createBackupHandlers(
  ctx: CoreOpsContext,
  state: () => BackupMockState,
): HttpHandler[] {
  const unauthorized = () => problem("unauthorized");
  const admin = () => ctx.signedIn() && ctx.user().root_admin;
  const deny = () => (ctx.signedIn() ? problem("forbidden") : unauthorized());
  const can = (server: Server, key: string) => grantsOf(ctx, server).includes(key);
  const list = (serverId: string) => {
    const s = state();
    s.backups[serverId] ??= [];
    return s.backups[serverId];
  };
  const restoring = (server: Server) =>
    server.restore_state === "pending" || server.restore_state === "running";

  /** Advances running backups and restores by one poll. */
  function advance(server: Server) {
    const s = state();
    for (const backup of list(server.id)) {
      const left = s.settleIn[backup.id];
      if (left === undefined) continue;
      if (left > 0) {
        s.settleIn[backup.id] = left - 1;
        if (backup.state === "pending") backup.state = "running";
        backup.progress = {
          operation_id: backup.id,
          bytes_done: (3 - left) * 200_000_000,
          bytes_total: 600_000_000,
          permille: Math.round(((3 - left) / 3) * 1000),
          updated_at: ctx.now(),
        };
      } else {
        delete s.settleIn[backup.id];
        Object.assign(backup, {
          state: "succeeded",
          progress: null,
          total_bytes: 600_000_000,
          bytes_added: 12_000_000,
          files: 4021,
          snapshot_id: "1".repeat(64),
          finished_at: ctx.now(),
        });
      }
    }
    // D39: a safety restore waits for its pre-backup and starts only when it is usable.
    const waiting = server.restore_result;
    if (
      server.restore_state === "pending" &&
      s.restoreIn[server.id] === undefined &&
      waiting?.pre_backup_id != null
    ) {
      const pre = list(server.id).find((backup) => backup.id === waiting.pre_backup_id);
      if (pre?.state === "succeeded" && !pre.incomplete) {
        s.restoreIn[server.id] = 4;
        server.runtime_state = "offline";
      } else if (pre === undefined || pre.state === "failed") {
        server.restore_state = null;
        server.restore_result = {
          ...waiting,
          state: "failed",
          error_type: pre?.error_type ?? "urn:halvo:problem:backup_failed",
        };
      }
    }
    const restoreLeft = s.restoreIn[server.id];
    if (restoreLeft !== undefined) {
      if (restoreLeft > 0) {
        s.restoreIn[server.id] = restoreLeft - 1;
        server.restore_state = "running";
        server.restore_progress = {
          operation_id: "rst_01jd0000000000000000000001",
          bytes_done: 100_000_000 * (4 - restoreLeft),
          bytes_total: 400_000_000,
          permille: 250 * (4 - restoreLeft),
          updated_at: ctx.now(),
        };
      } else {
        delete s.restoreIn[server.id];
        server.restore_state = null;
        server.restore_progress = null;
        // D112: the mock's restores succeed but skip absolute symlinks, so the
        // warning shows after success (more skipped than the 16-path sample).
        if (server.restore_result !== null && server.restore_result !== undefined) {
          server.restore_result = {
            ...server.restore_result,
            state: "succeeded",
            phase_reached: "done",
            skipped_absolute_symlinks: 21,
            skipped_sample: skippedSample(16),
          };
        }
      }
    }
    ctx.save();
  }

  return [
    onGet("/api/client/servers/{server_id}/backups", ({ params }) => {
      if (!ctx.signedIn()) return unauthorized();
      const server = reachable(ctx, params.server_id);
      if (server === undefined) return problem("not_found");
      if (!can(server, "server.backups.read")) return problem("forbidden");
      advance(server);
      return json({ data: list(server.id) });
    }),
    onPost("/api/client/servers/{server_id}/backups", async ({ params, request }) => {
      if (!ctx.signedIn()) return unauthorized();
      const server = reachable(ctx, params.server_id);
      if (server === undefined) return problem("not_found");
      if (!can(server, "server.backups.create")) return problem("forbidden");
      if (server.suspended === true) return problem("server_suspended");
      if (restoring(server)) return problem("server_restoring");
      if (state().targets.length === 0) return problem("backup_target_unavailable");
      const body = await request.json();
      const backups = list(server.id);
      const counted = backups.filter((backup) => backup.state !== "failed").length;
      if (counted >= (server.backup_limit ?? 0)) return problem("backup_limit_reached");
      const recent = backups.filter(
        (backup) => Date.parse(backup.created_at) > Date.now() - 600_000,
      );
      if (recent.length >= 2) return problem("rate_limited", { retryAfterSeconds: 420 });
      const id = ctx.nextId("bkp");
      const backup: Backup = {
        ...makeBackup(),
        id,
        name: body.name ?? `Backup at ${new Date().toISOString().slice(0, 19).replace("T", " ")}`,
        ignored: body.ignored ?? [],
        locked: body.locked ?? false,
        state: "pending",
        bytes_added: null,
        total_bytes: null,
        files: null,
        snapshot_id: null,
        created_at: ctx.now(),
        started_at: null,
        finished_at: null,
        progress: null,
      };
      backups.unshift(backup);
      state().settleIn[id] = 3;
      ctx.save();
      return json(backup, 202);
    }),
    onGet("/api/client/servers/{server_id}/backups/{backup_id}", ({ params }) => {
      const server = reachable(ctx, params.server_id);
      const backup = list(params.server_id).find((candidate) => candidate.id === params.backup_id);
      if (server === undefined || backup === undefined) return problem("not_found");
      return json(backup);
    }),
    onPatch("/api/client/servers/{server_id}/backups/{backup_id}", async ({ params, request }) => {
      const server = reachable(ctx, params.server_id);
      const backup = list(params.server_id).find((candidate) => candidate.id === params.backup_id);
      if (server === undefined || backup === undefined) return problem("not_found");
      if (!can(server, "server.backups.delete")) return problem("forbidden");
      const body = await request.json();
      if (body.name !== undefined) backup.name = body.name;
      if (body.locked !== undefined) backup.locked = body.locked;
      ctx.save();
      return json(backup);
    }),
    onDelete("/api/client/servers/{server_id}/backups/{backup_id}", ({ params }) => {
      const server = reachable(ctx, params.server_id);
      const backups = list(params.server_id);
      const backup = backups.find((candidate) => candidate.id === params.backup_id);
      if (server === undefined || backup === undefined) return problem("not_found");
      if (!can(server, "server.backups.delete")) return problem("forbidden");
      if (backup.locked) return problem("backup_locked");
      if (backup.state !== "succeeded" && backup.state !== "failed") return problem("backup_busy");
      if (restoring(server)) return problem("server_restoring");
      backups.splice(backups.indexOf(backup), 1);
      ctx.save();
      return new Response(null, { status: 202 });
    }),
    onPost(
      "/api/client/servers/{server_id}/backups/{backup_id}/restore",
      async ({ params, request }) => {
        const server = reachable(ctx, params.server_id);
        const backup = list(params.server_id).find(
          (candidate) => candidate.id === params.backup_id,
        );
        if (server === undefined || backup === undefined) return problem("not_found");
        if (!can(server, "server.backups.restore")) return problem("forbidden");
        if (backup.state !== "succeeded") return problem("backup_not_ready");
        if (restoring(server)) return problem("server_restoring");
        if (!server.node_online) return problem("node_offline");
        const body = await request.json();
        server.restore_state = "pending";
        server.restore_progress = null;
        server.runtime_state = "offline";
        state().restoreIn[server.id] = 4;
        const restore: Restore = {
          id: "rst_01jd0000000000000000000001",
          server_id: server.id,
          backup_id: backup.id,
          mode: body.mode,
          state: "pending",
          phase_reached: null,
          error_type: null,
          created_at: ctx.now(),
          skipped_absolute_symlinks: null,
          skipped_sample: null,
          pre_backup_id: null,
        };
        server.restore_result = restore;
        ctx.save();
        return json(restore, 202);
      },
    ),
    // SPEC-0015 D39 (TASK-0456): the pre-backup and a pending restore in one step.
    onPost(
      "/api/client/servers/{server_id}/backups/{backup_id}/restore-with-backup",
      async ({ params, request }) => {
        const server = reachable(ctx, params.server_id);
        const backups = list(params.server_id);
        const backup = backups.find((candidate) => candidate.id === params.backup_id);
        if (server === undefined || backup === undefined) return problem("not_found");
        const body = await request.json();
        if (
          !can(server, "server.backups.restore") ||
          !can(server, "server.backups.create") ||
          (body.pre_backup_locked === true && !can(server, "server.backups.delete"))
        ) {
          return problem("forbidden");
        }
        if (server.suspended === true) return problem("server_suspended");
        if (restoring(server) || server.restore_state === "failed") {
          return problem("server_restoring");
        }
        if (backup.state !== "succeeded") return problem("backup_not_ready");
        if (!server.node_online) return problem("node_offline");
        const counted = backups.filter((candidate) => candidate.state !== "failed").length;
        if (counted >= (server.backup_limit ?? 0)) return problem("backup_limit_reached");
        const now = ctx.now();
        const pre: Backup = {
          ...makeBackup(),
          id: ctx.nextId("bkp"),
          name: `Before restore ${now}`,
          locked: body.pre_backup_locked ?? false,
          state: "pending",
          bytes_added: null,
          total_bytes: null,
          files: null,
          snapshot_id: null,
          created_at: now,
          started_at: null,
          finished_at: null,
          progress: null,
          pre_restore_of: backup.id,
        };
        backups.unshift(pre);
        state().settleIn[pre.id] = 2;
        const restore: Restore = {
          id: ctx.nextId("rst"),
          server_id: server.id,
          backup_id: backup.id,
          mode: body.mode,
          state: "pending",
          phase_reached: null,
          error_type: null,
          created_at: now,
          skipped_absolute_symlinks: null,
          skipped_sample: null,
          pre_backup_id: pre.id,
        };
        server.restore_state = "pending";
        server.restore_progress = null;
        server.restore_result = restore;
        ctx.save();
        return json({ pre_backup: pre, restore }, 202);
      },
    ),
    // SPEC-0015 D38 (TASK-0456): the node's metadata-only comparison.
    onPost("/api/client/servers/{server_id}/backups/{backup_id}/comparison", ({ params }) => {
      const server = reachable(ctx, params.server_id);
      const backup = list(params.server_id).find((candidate) => candidate.id === params.backup_id);
      if (server === undefined || backup === undefined) return problem("not_found");
      if (!can(server, "server.backups.restore")) return problem("forbidden");
      if (restoring(server)) return problem("server_restoring");
      if (backup.state !== "succeeded") return problem("backup_not_ready");
      if (!server.node_online) return problem("node_offline");
      const s = state();
      s.comparisons ??= {};
      const current = s.comparisons[backup.id];
      if (current !== undefined && current.comparison.state === "pending") {
        return json(current.comparison, 202);
      }
      const comparison: BackupComparison = {
        id: ctx.nextId("bcm"),
        backup_id: backup.id,
        state: "pending",
        error_type: null,
        created_at: ctx.now(),
        finished_at: null,
        result: null,
      };
      s.comparisons[backup.id] = { comparison, polls: 1 };
      ctx.save();
      return json(comparison, 202);
    }),
    onGet("/api/client/servers/{server_id}/backups/{backup_id}/comparison", ({ params }) => {
      const server = reachable(ctx, params.server_id);
      if (server === undefined) return problem("not_found");
      if (!can(server, "server.backups.restore")) return problem("forbidden");
      const s = state();
      const entry = s.comparisons?.[params.backup_id];
      if (entry === undefined) return problem("not_found");
      if (entry.comparison.state === "pending") {
        if (entry.polls > 0) {
          entry.polls -= 1;
          return json(entry.comparison);
        }
        const finished = { ...entry.comparison, finished_at: ctx.now() };
        entry.comparison =
          s.compare === "failed" || s.compare === "unavailable"
            ? {
                ...finished,
                state: "failed",
                error_type:
                  s.compare === "failed"
                    ? "urn:halvo:problem:node_offline"
                    : "urn:halvo:problem:feature_unavailable",
              }
            : {
                ...finished,
                state: "succeeded",
                result: makeComparisonResult(s.compare === "incomplete" ? { complete: false } : {}),
              };
        ctx.save();
      }
      return json(entry.comparison);
    }),
    onPost("/api/client/servers/{server_id}/backups/{backup_id}/download", ({ params }) => {
      const server = reachable(ctx, params.server_id);
      const backup = list(params.server_id).find((candidate) => candidate.id === params.backup_id);
      if (server === undefined || backup === undefined) return problem("not_found");
      if (!can(server, "server.backups.download")) return problem("forbidden");
      if (backup.state !== "succeeded") return problem("backup_not_ready");
      if (!server.node_online) return problem("node_offline");
      const grant: BackupDownloadGrant = {
        download_id: ctx.nextId("bdl"),
        state: "preparing",
        url: null,
        token: null,
        expires_at: new Date(Date.now() + 600_000).toISOString(),
        error_type: null,
      };
      state().grants[grant.download_id] = { grant, polls: 1 };
      return json(grant, 202);
    }),
    onGet(
      "/api/client/servers/{server_id}/backups/{backup_id}/downloads/{download_id}",
      ({ params }) => {
        const entry = state().grants[params.download_id];
        if (entry === undefined) return problem("not_found");
        if (entry.polls > 0) {
          entry.polls -= 1;
          return json(entry.grant);
        }
        return json({
          ...entry.grant,
          state: "ready" as const,
          url: `${window.location.origin}/mock-daemon/api/servers/${params.server_id}/backups/${params.backup_id}/download`,
          token: "EXAMPLE.mock-backup-download.token",
        });
      },
    ),

    // Admin: targets, node binding, credentials.
    onGet("/api/application/backup-targets", () => {
      if (!admin()) return deny();
      const s = state();
      return json({
        data: s.targets.map((target) => ({
          ...target,
          node_ids: Object.entries(s.bindings)
            .filter(([, id]) => id === target.id)
            .map(([node]) => node),
        })),
      });
    }),
    onPost("/api/application/backup-targets", async ({ request }) => {
      if (!admin()) return deny();
      const body = await request.json();
      const s = state();
      const { s3, gateway_ca_pem: _ca, ...rest } = body;
      const target: BackupTarget = {
        ...makeBackupTarget(),
        ...rest,
        id: ctx.nextId("bkt"),
        root: body.root ?? null,
        gateway_url: body.gateway_url ?? null,
        s3:
          s3 === null || s3 === undefined
            ? null
            : {
                endpoint: s3.endpoint,
                region: s3.region,
                bucket: s3.bucket,
                prefix: s3.prefix,
                path_style: s3.path_style,
                access_key_id: s3.access_key_id,
                has_secret: s3.secret_access_key !== "",
              },
        protected: body.kind !== "node_local",
        max_bytes: body.max_bytes ?? null,
        min_free_bytes: body.min_free_bytes ?? null,
        allow_private_network: body.allow_private_network ?? false,
        is_default: body.is_default ?? false,
        repository_count: 0,
        used_bytes: null,
        used_measured_at: null,
        node_ids: [],
        created_at: ctx.now(),
      };
      if (target.is_default) for (const other of s.targets) other.is_default = false;
      s.targets.push(target);
      ctx.save();
      return json(target, 201);
    }),
    onPatch("/api/application/backup-targets/{target_id}", async ({ params, request }) => {
      if (!admin()) return deny();
      const s = state();
      const target = s.targets.find((candidate) => candidate.id === params.target_id);
      if (target === undefined) return problem("not_found");
      const body = await request.json();
      if (body.kind !== undefined && body.kind !== target.kind && target.repository_count > 0) {
        return problem("conflict");
      }
      const { s3, gateway_ca_pem: _ca, ...rest } = body;
      Object.assign(target, rest);
      if (s3 !== undefined) {
        target.s3 =
          s3 === null
            ? null
            : {
                endpoint: s3.endpoint,
                region: s3.region,
                bucket: s3.bucket,
                prefix: s3.prefix,
                path_style: s3.path_style,
                access_key_id: s3.access_key_id,
                has_secret: target.s3?.has_secret === true || (s3.secret_access_key ?? "") !== "",
              };
      }
      if (target.is_default) {
        for (const other of s.targets) if (other !== target) other.is_default = false;
      }
      target.protected = target.kind !== "node_local";
      ctx.save();
      return json(target);
    }),
    onDelete("/api/application/backup-targets/{target_id}", ({ params }) => {
      if (!admin()) return deny();
      const s = state();
      const target = s.targets.find((candidate) => candidate.id === params.target_id);
      if (target === undefined) return problem("not_found");
      if (target.repository_count > 0) return problem("backup_target_in_use");
      s.targets.splice(s.targets.indexOf(target), 1);
      ctx.save();
      return new Response(null, { status: 204 });
    }),
    onPost("/api/application/backup-targets/{target_id}/test", ({ params }) => {
      if (!admin()) return deny();
      const target = state().targets.find((candidate) => candidate.id === params.target_id);
      if (target === undefined) return problem("not_found");
      return json(
        target.kind === "gateway_s3"
          ? {
              ok: false,
              error_type: "urn:halvo:problem:backup_target_unavailable",
              detail: "S3 answered 403 AccessDenied for the probe repository.",
            }
          : { ok: true, error_type: null, detail: "" },
      );
    }),
    onPut("/api/application/nodes/{node_id}/backup-target", async ({ params, request }) => {
      if (!admin()) return deny();
      const body = await request.json();
      state().bindings[params.node_id] = body.target_id;
      ctx.save();
      return json({ node_id: params.node_id, target_id: body.target_id });
    }),
    onPost("/api/application/backup-repositories/{repository_id}/rotate-credential", () => {
      if (!admin()) return deny();
      return new Response(null, { status: 202 });
    }),

    // Admin: every backup.
    onGet("/api/application/backups", ({ request }) => {
      if (!admin()) return deny();
      const query = new URL(request.url).searchParams;
      const all: AdminBackup[] = [
        ...ctx
          .servers()
          .flatMap((server) => list(server.id).map((backup) => toAdmin(server, backup))),
        ...state().orphans,
      ];
      const filtered = all.filter(
        (backup) =>
          (query.get("server_id") === null || backup.server_id === query.get("server_id")) &&
          (query.get("node_id") === null || backup.node_id === query.get("node_id")) &&
          (query.get("state") === null || backup.state === query.get("state")) &&
          (query.get("orphaned") === null || String(backup.orphaned) === query.get("orphaned")),
      );
      return json({ data: filtered, next_cursor: null });
    }),
    onGet("/api/application/backups/{backup_id}/description", ({ params }) => {
      if (!admin()) return deny();
      const server = ctx
        .servers()
        .find((candidate) => list(candidate.id).some((backup) => backup.id === params.backup_id));
      const orphan = state().orphans.find((backup) => backup.id === params.backup_id);
      if (server === undefined && orphan === undefined) return problem("not_found");
      return json({
        format: "halvo.server-description/v1" as const,
        name: server?.name ?? orphan?.origin_server_name ?? "Restored",
        egg_id: "egg_01jd0000000000000000000001",
        egg_version: 1,
        image_label: "Java 21",
        startup_label: "Default",
        variables: [],
        limits: {
          memory_mib: 2048,
          cpu_percent: 150,
          disk_mib: 8192,
          unlimited: { cpu: false, disk: false },
        },
        container_port: 25565,
        allocations: ["203.0.113.5:25565", "[2001:db8::5]:25565"],
        created_at: "2026-11-01T10:00:00Z",
      });
    }),
    onPatch("/api/application/backups/{backup_id}", async ({ params, request }) => {
      if (!admin()) return deny();
      const body = await request.json();
      const orphan = state().orphans.find((backup) => backup.id === params.backup_id);
      if (orphan !== undefined) {
        if (body.name !== undefined) orphan.name = body.name;
        if (body.locked !== undefined) orphan.locked = body.locked;
        ctx.save();
        return json(orphan);
      }
      for (const server of ctx.servers()) {
        const backup = list(server.id).find((candidate) => candidate.id === params.backup_id);
        if (backup === undefined) continue;
        if (body.name !== undefined) backup.name = body.name;
        if (body.locked !== undefined) backup.locked = body.locked;
        ctx.save();
        return json(toAdmin(server, backup));
      }
      return problem("not_found");
    }),
    onDelete("/api/application/backups/{backup_id}", ({ params }) => {
      if (!admin()) return deny();
      const s = state();
      const orphan = s.orphans.find((backup) => backup.id === params.backup_id);
      if (orphan !== undefined) {
        if (orphan.locked) return problem("backup_locked");
        s.orphans.splice(s.orphans.indexOf(orphan), 1);
        ctx.save();
        return new Response(null, { status: 202 });
      }
      for (const server of ctx.servers()) {
        const backups = list(server.id);
        const backup = backups.find((candidate) => candidate.id === params.backup_id);
        if (backup === undefined) continue;
        if (backup.locked) return problem("backup_locked");
        backups.splice(backups.indexOf(backup), 1);
        ctx.save();
        return new Response(null, { status: 202 });
      }
      return problem("not_found");
    }),
    onPost("/api/application/backups/{backup_id}/restore", async ({ params, request }) => {
      if (!admin()) return deny();
      const body = await request.json();
      const target = ctx.servers().find((candidate) => candidate.id === body.server_id);
      if (target === undefined) return problem("not_found");
      if (target.node_id !== NODE) return problem("backup_wrong_node");
      if (restoring(target)) return problem("server_restoring");
      target.restore_state = "pending";
      state().restoreIn[target.id] = 4;
      const restore: Restore = {
        id: "rst_01jd0000000000000000000002",
        server_id: target.id,
        backup_id: params.backup_id,
        mode: body.mode,
        state: "pending",
        phase_reached: null,
        error_type: null,
        created_at: ctx.now(),
        skipped_absolute_symlinks: null,
        skipped_sample: null,
      };
      target.restore_result = restore;
      ctx.save();
      return json(restore, 202);
    }),
    onPost("/api/application/backups/{backup_id}/force-fail", () => {
      if (!admin()) return deny();
      // The mock never holds the proof of D84.
      return problem("backup_busy");
    }),
    onGet("/api/application/backups/suspicious", ({ request }) => {
      if (!admin()) return deny();
      const kind = new URL(request.url).searchParams.get("kind");
      return json({
        data: state().suspicious.filter((item) => kind === null || item.kind === kind),
        next_cursor: null,
      });
    }),
    onPost(
      "/api/application/backups/suspicious/{suspicious_id}/review",
      async ({ params, request }) => {
        if (!admin()) return deny();
        const s = state();
        const item = s.suspicious.find(
          (candidate) => String(candidate.id) === params.suspicious_id,
        );
        if (item === undefined) return problem("not_found");
        const body = await request.json();
        if (body.action === "delete") s.suspicious.splice(s.suspicious.indexOf(item), 1);
        else item.reviewed = true;
        ctx.save();
        return new Response(null, { status: 200 });
      },
    ),
    onGet("/api/application/recovery", () => {
      if (!admin()) return deny();
      return json(state().recovery);
    }),
    onPatch("/api/application/servers/{server_id}/feature-limits", async ({ params, request }) => {
      if (!admin()) return deny();
      const server = ctx.servers().find((candidate) => candidate.id === params.server_id);
      if (server === undefined) return problem("not_found");
      const body = await request.json();
      server.backup_limit = body.backup_limit;
      // SPEC-0007 Behavior § 3: absent keeps the database limit.
      if (body.database_limit !== undefined) server.database_limit = body.database_limit;
      ctx.save();
      return json({
        backup_limit: body.backup_limit,
        ...(server.database_limit !== undefined ? { database_limit: server.database_limit } : {}),
      });
    }),
  ];
}
