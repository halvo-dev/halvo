// TASK-0589: export and import of schedules, delete-files tasks, deleting all
// backups, checksums, resumable downloads and the backups of a transfer in the
// MSW-backed preview. These handlers come before the older ones and answer only
// what is new; everything else falls through to them (an undefined answer).
//
// Without a switch the panel answers like today's: a delete-files task and a
// selection of backups are refused, a download cannot be canceled or resumed.
// Opening a page with `?mock-lifecycle=today` adds checksums and node-local
// backups to the seed; `?mock-lifecycle=next` switches this tab to a panel and
// nodes that have all of it.
import type { HttpHandler } from "msw";
import type { BackupDownloadGrant } from "@/features/backups/backup-model";
import { exportFileName, type ScheduleDocument } from "@/features/schedules/schedule-import";
import { type Schedule, taskPermission } from "@/features/schedules/schedule-model";
import type { Backup } from "@/lib/api";
import { backupId, LOBBY_ID, makeBackup, makeGrant } from "@/mocks/backup-fixtures";
import type { BackupMockState } from "@/mocks/backups";
import { type CoreOpsContext, grantsOf, reachable } from "@/mocks/core-ops";
import { json, onDelete, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { makeRun, makeSchedule, makeTask } from "@/mocks/schedule-db-fixtures";
import { previewInstants, type ScheduleDbMockState } from "@/mocks/schedules-databases";

type Lifecycle = "today" | "next";

const LIFECYCLE_KEY = "halvo.mock-lifecycle";
const CLEANUP_ID = "sch_01jd0000000000000000000589";
const EXPORT_BYTES = 734_003_200;
const EXPORT_SHA256 = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08";
/** Reads until an export is finished: long enough to look at it and to cancel it. */
const EXPORT_POLLS = 4;

function lifecycle(): Lifecycle | undefined {
  try {
    const wanted = new URLSearchParams(window.location.search).get("mock-lifecycle");
    if (wanted !== null) window.sessionStorage.setItem(LIFECYCLE_KEY, wanted);
    const value = window.sessionStorage.getItem(LIFECYCLE_KEY);
    return value === "today" || value === "next" ? value : undefined;
  } catch {
    return undefined;
  }
}

/** The seeded backups with checksums, kept on the node, and one on a gateway. */
function enrich(state: BackupMockState, kind: Lifecycle) {
  const backups = state.backups[LOBBY_ID];
  if (backups === undefined || backups.length === 0) return;
  if (backups.some((backup) => backup.content_digest !== undefined)) return;
  for (const [index, backup] of backups.entries()) {
    if (backup.state === "succeeded") {
      backup.content_digest = String(index).repeat(4).padEnd(64, "4f1c2a9be0d34f7c");
      backup.target_kind = "node_local";
    } else if (kind === "next" && backup.state !== "failed") {
      state.settleIn[backup.id] = 1;
    }
  }
  backups.push(
    makeBackup({
      id: backupId(8),
      name: "Monatssicherung auf dem Gateway mit einem ausführlichen Namen",
      content_digest: "c".repeat(64),
      created_at: "2026-11-01T08:00:00Z",
    }),
  );
}

/** A schedule whose delete-files task the node ran on its own: only such a run names its paths. */
function seedCleanup(state: ScheduleDbMockState) {
  const list = state.schedules[LOBBY_ID];
  if (list === undefined || list.some((schedule) => schedule.id === CLEANUP_ID)) return;
  const step = { started_at: "2026-11-24T04:30:01Z", finished_at: "2026-11-24T04:30:03Z" };
  list.push(
    makeSchedule({
      id: CLEANUP_ID,
      name: "World cleanup",
      cron: "30 5 * * *",
      tasks: [
        makeTask({
          id: "tsk_01jd0000000000000000000591",
          action: "delete_files",
          payload: { delete_files: ["logs/old.log", "world_nether"] },
          continue_on_failure: true,
        }),
        makeTask({
          id: "tsk_01jd0000000000000000000592",
          sequence: 2,
          action: "delete_files",
          payload: { delete_files: ["cache/\u202egnp.exe"] },
        }),
      ],
    }),
  );
  state.runs[CLEANUP_ID] = [
    makeRun({
      id: "srn_01jd0000000000000000000591",
      state: "failed",
      scheduled_for: "2026-11-24T04:30:00Z",
      ...step,
      steps: [
        { sequence: 1, state: "succeeded", error_type: null, ...step },
        { sequence: 2, state: "timed_out", error_type: null, ...step },
      ],
    }),
  ];
}

export function createLifecycleParityHandlers(
  ctx: CoreOpsContext,
  state: () => { backups: BackupMockState; scheduleDb: ScheduleDbMockState },
): HttpHandler[] {
  // Before the app starts: a redirect of the router drops the switch from the address.
  lifecycle();

  function client(serverId: string, permission: string) {
    if (!ctx.signedIn()) return { error: problem("unauthorized") } as const;
    const server = reachable(ctx, serverId);
    if (server === undefined) return { error: problem("not_found") } as const;
    if (!grantsOf(ctx, server).includes(permission)) {
      return { error: problem("forbidden") } as const;
    }
    return { server } as const;
  }

  /** The panel's answer to a delete-files task the node cannot run. */
  function refusedTask(tasks: ScheduleDocument["schedule"]["tasks"], prefix = "") {
    if (lifecycle() === "next") return undefined;
    const index = (tasks ?? []).findIndex((task) => task.action === "delete_files");
    if (index < 0) return undefined;
    return problem("validation_failed", {
      errors: [{ pointer: `${prefix}/tasks/${index}/action`, code: "validation_failed" }],
    });
  }

  function seedBackups() {
    const kind = lifecycle();
    if (kind !== undefined) enrich(state().backups, kind);
  }

  return [
    onGet("/api/client/servers/{server_id}/schedules", () => {
      if (lifecycle() === "next") seedCleanup(state().scheduleDb);
      return undefined;
    }),
    onPost("/api/client/servers/{server_id}/schedules/import", async ({ params, request }) => {
      const found = client(params.server_id, "server.schedules.create");
      if ("error" in found) return found.error;
      const { schedule: wanted } = await request.json();
      if (previewInstants(wanted.cron) === undefined) {
        return problem("cron_invalid", {
          errors: [{ pointer: "/schedule/cron", code: "cron_invalid" }],
        });
      }
      const refused = refusedTask(wanted.tasks, "/schedule");
      if (refused !== undefined) return refused;
      const grants = grantsOf(ctx, found.server);
      const tasks = (wanted.tasks ?? []).map((task) => ({
        ...task,
        id: ctx.nextId("tsk"),
        offset_seconds: task.offset_seconds ?? 0,
        continue_on_failure: task.continue_on_failure ?? false,
      })) as Schedule["tasks"];
      if (!tasks.every((task) => grants.includes(taskPermission(task)))) {
        return problem("forbidden");
      }
      const list = state().scheduleDb.schedules[params.server_id] ?? [];
      if (list.length >= 20) return problem("schedule_limit_reached");
      const active = wanted.active ?? true;
      const schedule: Schedule = {
        id: ctx.nextId("sch"),
        name: wanted.name,
        cron: wanted.cron,
        timezone: wanted.timezone ?? "UTC",
        active,
        only_when_online: wanted.only_when_online ?? false,
        next_run_at: active ? new Date(Date.now() + 3_600_000).toISOString() : null,
        last_run_at: null,
        last_run_state: null,
        paused_reason: null,
        authority_user_id: ctx.user().id,
        tasks,
        created_at: ctx.now(),
        updated_at: ctx.now(),
      };
      state().scheduleDb.schedules[params.server_id] = [...list, schedule];
      ctx.save();
      return json(schedule, 201);
    }),
    onGet("/api/client/servers/{server_id}/schedules/{schedule_id}/export", ({ params }) => {
      const found = client(params.server_id, "server.schedules.read");
      if ("error" in found) return found.error;
      const schedule = (state().scheduleDb.schedules[params.server_id] ?? []).find(
        (candidate) => candidate.id === params.schedule_id,
      );
      if (schedule === undefined) return problem("not_found");
      const document = {
        format: "halvo.schedule.v1",
        schedule: {
          name: schedule.name,
          cron: schedule.cron,
          timezone: schedule.timezone,
          active: schedule.active,
          only_when_online: schedule.only_when_online,
          tasks: schedule.tasks.map(({ id: _id, ...task }) => task),
        },
      } as ScheduleDocument;
      const response = json(document);
      response.headers.set(
        "Content-Disposition",
        `attachment; filename="${exportFileName(schedule.name)}"`,
      );
      return response;
    }),
    onPost("/api/client/servers/{server_id}/schedules", async ({ request }) =>
      refusedTask((await request.clone().json()).tasks),
    ),
    onPatch("/api/client/servers/{server_id}/schedules/{schedule_id}", async ({ request }) =>
      refusedTask((await request.clone().json()).tasks),
    ),

    onGet("/api/client/servers/{server_id}/backups", () => seedBackups()),
    onGet("/api/application/backups", () => seedBackups()),
    onDelete("/api/client/servers/{server_id}/backups", ({ params }) => {
      const found = client(params.server_id, "server.backups.delete");
      if ("error" in found) return found.error;
      const { restore_state } = found.server;
      if (restore_state === "pending" || restore_state === "running") {
        return problem("server_restoring");
      }
      const backups: Backup[] = state().backups.backups[params.server_id] ?? [];
      if (backups.some((backup) => backup.locked)) return problem("backup_locked");
      if (backups.some((backup) => backup.state !== "succeeded" && backup.state !== "failed")) {
        return problem("backup_busy");
      }
      state().backups.backups[params.server_id] = [];
      ctx.save();
      return new Response(null, { status: 202 });
    }),
    onPost("/api/client/servers/{server_id}/backups/{backup_id}/download", ({ params }) => {
      if (lifecycle() !== "next") return undefined;
      const found = client(params.server_id, "server.backups.download");
      if ("error" in found) return found.error;
      const grant: BackupDownloadGrant = makeGrant({
        download_id: ctx.nextId("bdl"),
        progress_bytes: 0,
      });
      state().backups.grants[grant.download_id] = { grant, polls: EXPORT_POLLS };
      return json(grant, 202);
    }),
    onGet(
      "/api/client/servers/{server_id}/backups/{backup_id}/downloads/{download_id}",
      ({ params }) => {
        if (lifecycle() !== "next") return undefined;
        const entry = state().backups.grants[params.download_id];
        if (entry === undefined) return problem("not_found");
        if (entry.polls > 0) {
          entry.polls -= 1;
          const done = (EXPORT_POLLS - entry.polls) / (EXPORT_POLLS + 1);
          return json({ ...entry.grant, progress_bytes: Math.round(EXPORT_BYTES * done) });
        }
        const backup = (state().backups.backups[params.server_id] ?? []).find(
          (candidate) => candidate.id === params.backup_id,
        );
        if (backup !== undefined) {
          backup.archive_sha256 = EXPORT_SHA256;
          backup.archive_sha256_at = ctx.now();
        }
        const { progress_bytes: _progress, ...grant } = entry.grant;
        return json({
          ...grant,
          state: "ready" as const,
          url: `${window.location.origin}/mock-daemon/api/servers/${params.server_id}/backups/${params.backup_id}/download`,
          token: "EXAMPLE.mock-backup-download.token",
          resumable: true,
          size_bytes: EXPORT_BYTES,
          sha256: EXPORT_SHA256,
        });
      },
    ),
    onDelete(
      "/api/client/servers/{server_id}/backups/{backup_id}/downloads/{download_id}",
      ({ params }) => {
        if (lifecycle() !== "next") return problem("not_implemented");
        delete state().backups.grants[params.download_id];
        return new Response(null, { status: 204 });
      },
    ),

    onPost("/api/application/servers/{server_id}/transfer", async ({ request }) => {
      const body = await request.clone().json();
      if (body.take_backup_ids === undefined || lifecycle() === "next") return undefined;
      return problem("validation_failed", {
        errors: [{ pointer: "/take_backup_ids", code: "validation_failed" }],
      });
    }),
  ];
}
