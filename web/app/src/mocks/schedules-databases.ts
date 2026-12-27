// The SPEC-0007 part of the MSW-backed preview (TASK-0065): schedules, runs,
// the cron preview, databases with their operations, database hosts and
// orphans. Typed from the generated client like panel.ts; it follows the spec
// closely enough to drive the UI, not to replace the panel's tests. The cron
// preview here is a rough stand-in for the panel's evaluator (mock builds
// only); the app itself never evaluates cron.
import type { HttpHandler } from "msw";
import type {
  Database,
  DatabaseHost,
  DatabaseOperation,
  OrphanedDatabase,
} from "@/features/databases/database-model";
import type {
  Schedule,
  ScheduleRun,
  ScheduleTask,
  TaskCreate,
} from "@/features/schedules/schedule-model";
import { taskPermission } from "@/features/schedules/schedule-model";
import { type CoreOpsContext, grantsOf, reachable } from "@/mocks/core-ops";
import { json, onDelete, onGet, onPatch, onPost, problem } from "@/mocks/http";
import {
  databaseStates,
  makeDatabaseHost,
  makeOperation,
  makeOrphan,
  runStates,
  scheduleStates,
} from "@/mocks/schedule-db-fixtures";

export interface ScheduleDbMockState {
  schedules: Record<string, Schedule[]>;
  runs: Record<string, ScheduleRun[]>;
  databases: Record<string, Database[]>;
  operations: Record<string, DatabaseOperation>;
  hosts: DatabaseHost[];
  orphans: OrphanedDatabase[];
  /** GET polls left per run or operation until it settles. */
  settleIn: Record<string, number>;
}

const LOBBY = "srv_01jd0000000000000000000001";

export function initialScheduleDb(withServers: boolean, noHosts = false): ScheduleDbMockState {
  return {
    schedules: withServers ? { [LOBBY]: scheduleStates() } : {},
    runs: withServers ? { sch_01jd0000000000000000000001: runStates() } : {},
    databases: withServers && !noHosts ? { [LOBBY]: databaseStates() } : {},
    operations: withServers
      ? {
          dbo_01jd0000000000000000000002: makeOperation({
            id: "dbo_01jd0000000000000000000002",
            database_id: "db_01jd0000000000000000000002",
            kind: "rotate",
            state: "unknown",
            phase: "none",
            attempt: 2,
            error_type: "urn:halvo:problem:database_host_unreachable",
            next_attempt_at: "2026-11-24T10:05:00Z",
          }),
        }
      : {},
    hosts:
      withServers && !noHosts
        ? [
            makeDatabaseHost(),
            makeDatabaseHost({
              id: "dbh_01jd0000000000000000000002",
              name: "Externer MySQL-Cluster im Rechenzentrum Frankfurt (Produktion)",
              host: "mysql.intern.beispiel-hosting.example",
              display_address: "mysql.beispiel-hosting.example",
              port: 3306,
              engine: "mysql",
              version: "8.0.40",
              grant_escape: "literal",
              tls_mode: "required",
              allow_private_network: false,
              node_ids: [],
              container_access: [],
              max_databases: null,
              database_count: 0,
            }),
          ]
        : [],
    orphans: withServers && !noHosts ? [makeOrphan()] : [],
    settleIn: {},
  };
}

const CRON_BOUNDS = [
  [0, 59],
  [0, 23],
  [1, 31],
  [1, 12],
  [0, 7],
] as const;
const CRON_NAMES: Record<number, readonly string[]> = {
  3: ["", ..."jan feb mar apr may jun jul aug sep oct nov dec".split(" ")],
  4: "sun mon tue wed thu fri sat".split(" "),
};

/** Whether one field of an expression is inside its bounds, as the panel checks it. */
function validCronField(field: string, index: number): boolean {
  const [min, max] = CRON_BOUNDS[index] ?? [0, 0];
  const number = (text: string) => {
    const name = text === "" ? -1 : (CRON_NAMES[index] ?? []).indexOf(text.toLowerCase());
    if (name >= 0) return name;
    return /^\d+$/.test(text) ? Number(text) : Number.NaN;
  };
  return field.split(",").every((item) => {
    const [base = "", step, ...more] = item.split("/");
    if (more.length > 0 || (step !== undefined && !(/^\d+$/.test(step) && Number(step) >= 1))) {
      return false;
    }
    if (base === "*") return true;
    const [from = "", to, ...rest] = base.split("-");
    // A step needs a range or "*".
    if (rest.length > 0 || (to === undefined && step !== undefined)) return false;
    const first = number(from);
    const last = to === undefined ? first : number(to);
    return first >= min && last <= max && first <= last;
  });
}

/** A rough next-runs stand-in for the mock (D42 is the panel's job). */
export function previewInstants(cron: string): string[] | undefined {
  const macros: Record<string, string> = {
    "@hourly": "0 * * * *",
    "@daily": "0 0 * * *",
    "@weekly": "0 0 * * 0",
    "@monthly": "0 0 1 * *",
    "@yearly": "0 0 1 1 *",
  };
  const fields = (macros[cron] ?? cron).trim().split(/\s+/);
  if (fields.length !== 5 || !fields.every(validCronField)) return undefined;
  const [minute = "*", hour = "*", day = "*", month = "*", weekday = "*"] = fields;
  if (month === "2" && (day === "30" || day === "31")) return undefined;
  const start = new Date();
  start.setUTCSeconds(0, 0);
  const step = (() => {
    const every = /^\*\/(\d+)$/.exec(minute);
    if (minute === "*") return 60_000;
    if (every !== null) return Number(every[1]) * 60_000;
    if (hour === "*") return 3_600_000;
    if (weekday !== "*") return 7 * 86_400_000;
    if (day !== "*") return 30 * 86_400_000;
    return 86_400_000;
  })();
  if (/^\d+$/.test(minute)) start.setUTCMinutes(Number(minute));
  if (/^\d+$/.test(hour)) start.setUTCHours(Number(hour));
  while (start.getTime() <= Date.now()) start.setTime(start.getTime() + step);
  return Array.from({ length: 5 }, (_, index) =>
    new Date(start.getTime() + index * step).toISOString(),
  );
}

function validZone(zone: string): boolean {
  try {
    new Intl.DateTimeFormat("en", { timeZone: zone });
    return true;
  } catch {
    return false;
  }
}

function randomPassword(): string {
  const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789";
  const bytes = new Uint8Array(32);
  crypto.getRandomValues(bytes);
  return [...bytes].map((byte) => alphabet[byte % alphabet.length]).join("");
}

export function createScheduleDbHandlers(
  ctx: CoreOpsContext,
  state: () => ScheduleDbMockState,
): HttpHandler[] {
  const admin = () => ctx.signedIn() && ctx.user().root_admin;
  const deny = () => (ctx.signedIn() ? problem("forbidden") : problem("unauthorized"));
  const passwords: Record<string, string> = {};

  function client(serverId: string, permission: string) {
    if (!ctx.signedIn()) return { error: problem("unauthorized") } as const;
    const server = reachable(ctx, serverId);
    if (server === undefined) return { error: problem("not_found") } as const;
    if (!grantsOf(ctx, server).includes(permission))
      return { error: problem("forbidden") } as const;
    return { server } as const;
  }

  function holdsTasks(
    serverId: string,
    tasks: readonly Pick<ScheduleTask, "action" | "payload">[],
  ): boolean {
    const server = reachable(ctx, serverId);
    if (server === undefined) return false;
    const grants = grantsOf(ctx, server);
    return tasks.every((task) => grants.includes(taskPermission(task)));
  }

  function toTasks(tasks: readonly TaskCreate[] | undefined): ScheduleTask[] {
    return (tasks ?? []).map((task) => ({
      id: ctx.nextId("tsk"),
      sequence: task.sequence,
      action: task.action,
      payload: task.payload,
      offset_seconds: task.offset_seconds ?? 0,
      continue_on_failure: task.continue_on_failure ?? false,
    })) as ScheduleTask[];
  }

  function nextRun(schedule: Schedule): string | null {
    return schedule.active ? (previewInstants(schedule.cron)?.[0] ?? null) : null;
  }

  /** Settles a running run after a few polls. */
  function advanceRuns(scheduleId: string) {
    const runs = state().runs[scheduleId] ?? [];
    for (const run of runs) {
      if (run.state !== "running" && run.state !== "queued") continue;
      const left = (state().settleIn[run.id] ?? 0) - 1;
      state().settleIn[run.id] = left;
      if (left > 0) continue;
      run.state = "succeeded";
      run.finished_at = ctx.now();
      run.steps = run.steps.map((step) => ({
        ...step,
        state: "succeeded",
        finished_at: ctx.now(),
      }));
      for (const list of Object.values(state().schedules)) {
        const schedule = list.find((candidate) => candidate.id === scheduleId);
        if (schedule !== undefined) schedule.last_run_state = "succeeded";
      }
    }
  }

  /** Moves open operations forward and applies their effect to the database. */
  function advanceDatabases(serverId: string) {
    const list = state().databases[serverId] ?? [];
    for (const database of [...list]) {
      const id = database.current_operation_id;
      if (id === null) continue;
      const operation = state().operations[id];
      if (operation === undefined || operation.state === "unknown") continue;
      const left = (state().settleIn[id] ?? 0) - 1;
      state().settleIn[id] = left;
      if (left > 0) {
        operation.state = "running";
        operation.phase =
          operation.kind === "create"
            ? "schema_created"
            : operation.kind === "rotate"
              ? "altered"
              : "user_dropped";
        continue;
      }
      operation.state = "succeeded";
      operation.phase = "verified";
      operation.finished_at = ctx.now();
      database.current_operation_id = null;
      if (operation.kind === "delete") {
        state().databases[serverId] = (state().databases[serverId] ?? []).filter(
          (d) => d.id !== database.id,
        );
        for (const host of state().hosts)
          if (host.id === database.host_id) host.database_count -= 1;
      } else {
        database.state = "ready";
        if (operation.kind === "rotate") passwords[database.id] = randomPassword();
      }
    }
  }

  function startOperation(database: Database, kind: DatabaseOperation["kind"]): DatabaseOperation {
    const operation: DatabaseOperation = {
      id: ctx.nextId("dbo"),
      database_id: database.id,
      kind,
      state: "pending",
      phase: "none",
      attempt: 0,
      error_type: null,
      next_attempt_at: null,
      created_at: ctx.now(),
      finished_at: null,
    };
    state().operations[operation.id] = operation;
    state().settleIn[operation.id] = 3;
    database.current_operation_id = operation.id;
    database.state = kind === "create" ? "creating" : kind === "rotate" ? "rotating" : "deleting";
    return operation;
  }

  function createDatabase(
    serverId: string,
    body: { name: string; remote?: string; max_connections?: number; host_id?: string | null },
  ) {
    const server = ctx.servers().find((candidate) => candidate.id === serverId);
    if (server === undefined) return problem("not_found");
    if (!/^[a-z0-9_]{1,48}$/.test(body.name)) {
      return problem("validation_failed", {
        errors: [{ pointer: "/name", code: "validation_failed" }],
      });
    }
    const list = state().databases[serverId] ?? [];
    if (list.length >= (server.database_limit ?? 0)) return problem("database_limit_reached");
    const host =
      body.host_id !== undefined && body.host_id !== null
        ? state().hosts.find((candidate) => candidate.id === body.host_id)
        : [...state().hosts]
            .filter(
              (candidate) =>
                candidate.node_ids.length === 0 || candidate.node_ids.includes(server.node_id),
            )
            .sort((a, b) => a.database_count - b.database_count)[0];
    if (host === undefined) return problem("database_host_unavailable");
    const schema = `sq3h7k2mf_${body.name}`;
    if (list.some((database) => database.schema === schema)) return problem("conflict");
    const database: Database = {
      id: ctx.nextId("db"),
      host_id: host.id,
      host_name: host.name,
      host_address: host.display_address,
      port: host.port,
      schema,
      username: `uq3h7k2mf_${randomPassword().slice(0, 10).toLowerCase()}`,
      remote: body.remote ?? "%",
      max_connections: body.max_connections ?? 0,
      state: "creating",
      error_type: null,
      current_operation_id: null,
      created_at: ctx.now(),
    };
    startOperation(database, "create");
    passwords[database.id] = randomPassword();
    host.database_count += 1;
    state().databases[serverId] = [...list, database];
    ctx.save();
    return json(database, 202);
  }

  function findDatabase(serverId: string, databaseId: string) {
    return (state().databases[serverId] ?? []).find((database) => database.id === databaseId);
  }

  function rotate(serverId: string, databaseId: string) {
    const database = findDatabase(serverId, databaseId);
    if (database === undefined) return problem("not_found");
    if (database.state !== "ready") return problem("database_busy");
    const operation = startOperation(database, "rotate");
    ctx.save();
    return json(operation, 202);
  }

  function remove(serverId: string, databaseId: string) {
    const database = findDatabase(serverId, databaseId);
    if (database === undefined) return problem("not_found");
    if (database.state === "deleting") return problem("database_busy");
    const operation = startOperation(database, "delete");
    ctx.save();
    return json(operation, 202);
  }

  function operationOf(serverId: string, databaseId: string, operationId: string) {
    const operation = state().operations[operationId];
    if (operation === undefined || operation.database_id !== databaseId)
      return problem("not_found");
    if (findDatabase(serverId, databaseId) === undefined && operation.kind !== "delete") {
      return problem("not_found");
    }
    return json(operation);
  }

  return [
    // Schedules (TASK-0062 owns the real ones).
    onGet("/api/client/servers/{server_id}/schedules", ({ params }) => {
      const found = client(params.server_id, "server.schedules.read");
      if ("error" in found) return found.error;
      for (const schedule of state().schedules[params.server_id] ?? []) advanceRuns(schedule.id);
      ctx.save();
      return json({ data: state().schedules[params.server_id] ?? [] });
    }),
    onPost("/api/client/servers/{server_id}/schedules", async ({ params, request }) => {
      const found = client(params.server_id, "server.schedules.create");
      if ("error" in found) return found.error;
      const body = await request.json();
      if (body.name.trim() === "") {
        return problem("validation_failed", {
          errors: [{ pointer: "/name", code: "validation_failed" }],
        });
      }
      if (previewInstants(body.cron) === undefined) {
        return problem("cron_invalid", { errors: [{ pointer: "/cron", code: "cron_invalid" }] });
      }
      if (!holdsTasks(params.server_id, body.tasks ?? [])) return problem("forbidden");
      const list = state().schedules[params.server_id] ?? [];
      if (list.length >= 20) return problem("schedule_limit_reached");
      const schedule: Schedule = {
        id: ctx.nextId("sch"),
        name: body.name,
        cron: body.cron,
        timezone: body.timezone ?? "UTC",
        active: body.active ?? true,
        only_when_online: body.only_when_online ?? false,
        next_run_at: null,
        last_run_at: null,
        last_run_state: null,
        paused_reason: null,
        authority_user_id: ctx.user().id,
        tasks: toTasks(body.tasks),
        created_at: ctx.now(),
        updated_at: ctx.now(),
      };
      schedule.next_run_at = nextRun(schedule);
      state().schedules[params.server_id] = [...list, schedule];
      ctx.save();
      return json(schedule, 201);
    }),
    onPatch(
      "/api/client/servers/{server_id}/schedules/{schedule_id}",
      async ({ params, request }) => {
        const found = client(params.server_id, "server.schedules.update");
        if ("error" in found) return found.error;
        const schedule = (state().schedules[params.server_id] ?? []).find(
          (s) => s.id === params.schedule_id,
        );
        if (schedule === undefined) return problem("not_found");
        const body = await request.json();
        if (body.cron !== undefined && previewInstants(body.cron) === undefined) {
          return problem("cron_invalid", { errors: [{ pointer: "/cron", code: "cron_invalid" }] });
        }
        const tasks = body.tasks !== undefined ? toTasks(body.tasks) : schedule.tasks;
        // D63: the resulting task set counts, even for a rename or pause.
        if (!holdsTasks(params.server_id, tasks)) return problem("forbidden");
        Object.assign(schedule, {
          ...(body.name !== undefined ? { name: body.name } : {}),
          ...(body.cron !== undefined ? { cron: body.cron } : {}),
          ...(body.timezone !== undefined ? { timezone: body.timezone } : {}),
          ...(body.active !== undefined ? { active: body.active } : {}),
          ...(body.only_when_online !== undefined
            ? { only_when_online: body.only_when_online }
            : {}),
          tasks,
          authority_user_id: ctx.user().id,
          updated_at: ctx.now(),
        });
        if (schedule.active) schedule.paused_reason = null;
        schedule.next_run_at = nextRun(schedule);
        ctx.save();
        return json(schedule);
      },
    ),
    onDelete("/api/client/servers/{server_id}/schedules/{schedule_id}", ({ params }) => {
      const found = client(params.server_id, "server.schedules.delete");
      if ("error" in found) return found.error;
      state().schedules[params.server_id] = (state().schedules[params.server_id] ?? []).filter(
        (schedule) => schedule.id !== params.schedule_id,
      );
      ctx.save();
      return new Response(null, { status: 204 });
    }),
    onPost("/api/client/servers/{server_id}/schedules/{schedule_id}/execute", ({ params }) => {
      const found = client(params.server_id, "server.schedules.update");
      if ("error" in found) return found.error;
      const schedule = (state().schedules[params.server_id] ?? []).find(
        (s) => s.id === params.schedule_id,
      );
      if (schedule === undefined) return problem("not_found");
      if (!holdsTasks(params.server_id, schedule.tasks)) return problem("forbidden");
      const runs = state().runs[schedule.id] ?? [];
      if (
        runs.some(
          (run) => run.state === "running" || run.state === "queued" || run.state === "waiting",
        )
      ) {
        return problem("schedule_running");
      }
      const run: ScheduleRun = {
        id: ctx.nextId("run"),
        kind: "manual",
        state: "running",
        scheduled_for: null,
        started_at: ctx.now(),
        finished_at: null,
        steps: schedule.tasks.map((task) => ({
          sequence: task.sequence,
          state: task.sequence === 1 ? "running" : "pending",
          error_type: null,
          started_at: task.sequence === 1 ? ctx.now() : null,
          finished_at: null,
        })),
      };
      state().runs[schedule.id] = [run, ...runs].slice(0, 50);
      state().settleIn[run.id] = 3;
      schedule.last_run_at = ctx.now();
      schedule.last_run_state = "running";
      ctx.save();
      return json(run, 202);
    }),
    onGet("/api/client/servers/{server_id}/schedules/{schedule_id}/runs", ({ params }) => {
      const found = client(params.server_id, "server.schedules.read");
      if ("error" in found) return found.error;
      advanceRuns(params.schedule_id);
      ctx.save();
      return json({ data: state().runs[params.schedule_id] ?? [] });
    }),
    onPost("/api/client/cron/preview", async ({ request }) => {
      if (!ctx.signedIn()) return problem("unauthorized");
      const body = await request.json();
      const timezone = body.timezone ?? "UTC";
      if (!validZone(timezone)) {
        return problem("validation_failed", {
          errors: [{ pointer: "/timezone", code: "validation_failed" }],
        });
      }
      const next = previewInstants(body.cron.trim());
      if (next === undefined) {
        return problem("cron_invalid", { errors: [{ pointer: "/cron", code: "cron_invalid" }] });
      }
      return json({ timezone, next });
    }),

    // Databases (TASK-0063 owns the real ones).
    onGet("/api/client/servers/{server_id}/databases", ({ params }) => {
      const found = client(params.server_id, "server.databases.read");
      if ("error" in found) return found.error;
      advanceDatabases(params.server_id);
      ctx.save();
      return json({ data: state().databases[params.server_id] ?? [] });
    }),
    onPost("/api/client/servers/{server_id}/databases", async ({ params, request }) => {
      const found = client(params.server_id, "server.databases.create");
      if ("error" in found) return found.error;
      return createDatabase(params.server_id, await request.json());
    }),
    onGet("/api/client/servers/{server_id}/databases/{database_id}/password", ({ params }) => {
      const found = client(params.server_id, "server.databases.view_password");
      if ("error" in found) return found.error;
      const database = findDatabase(params.server_id, params.database_id);
      if (database === undefined) return problem("not_found");
      if (database.state !== "ready") return problem("database_busy");
      passwords[database.id] ??= randomPassword();
      return json({ password: passwords[database.id] ?? "" });
    }),
    onPost("/api/client/servers/{server_id}/databases/{database_id}/password", ({ params }) => {
      const found = client(params.server_id, "server.databases.update");
      if ("error" in found) return found.error;
      return rotate(params.server_id, params.database_id);
    }),
    onGet(
      "/api/client/servers/{server_id}/databases/{database_id}/operations/{operation_id}",
      ({ params }) => {
        const found = client(params.server_id, "server.databases.read");
        if ("error" in found) return found.error;
        return operationOf(params.server_id, params.database_id, params.operation_id);
      },
    ),
    onDelete("/api/client/servers/{server_id}/databases/{database_id}", ({ params }) => {
      const found = client(params.server_id, "server.databases.delete");
      if ("error" in found) return found.error;
      return remove(params.server_id, params.database_id);
    }),

    // Admin.
    onGet("/api/application/database-hosts", () => {
      if (!admin()) return deny();
      return json({ data: state().hosts, next_cursor: null });
    }),
    onPost("/api/application/database-hosts", async ({ request }) => {
      if (!admin()) return deny();
      const body = await request.json();
      if (body.host.includes("unreachable")) return problem("database_host_unreachable");
      const host: DatabaseHost = {
        id: ctx.nextId("dbh"),
        name: body.name,
        host: body.host,
        port: body.port,
        display_address: body.display_address ?? body.host,
        admin_user: body.admin_user,
        max_databases: body.max_databases ?? null,
        tls_mode: body.tls_mode ?? "verify_identity",
        allow_private_network: body.allow_private_network ?? false,
        node_ids: body.node_ids ?? [],
        container_access: body.container_access ?? [],
        has_password: true,
        engine: "mariadb",
        version: "10.11.9",
        grant_escape: "escaped",
        database_count: 0,
        created_at: ctx.now(),
      };
      state().hosts.push(host);
      ctx.save();
      return json(host, 201);
    }),
    onGet("/api/application/database-hosts/{host_id}", ({ params }) => {
      if (!admin()) return deny();
      const host = state().hosts.find((candidate) => candidate.id === params.host_id);
      return host === undefined ? problem("not_found") : json(host);
    }),
    onPatch("/api/application/database-hosts/{host_id}", async ({ params, request }) => {
      if (!admin()) return deny();
      const host = state().hosts.find((candidate) => candidate.id === params.host_id);
      if (host === undefined) return problem("not_found");
      const body = await request.json();
      if (
        host.database_count > 0 &&
        ((body.host !== undefined && body.host !== host.host) ||
          (body.port !== undefined && body.port !== host.port))
      ) {
        return problem("database_host_in_use");
      }
      const { admin_password: _password, ca_pem: _ca, ...rest } = body;
      Object.assign(
        host,
        Object.fromEntries(Object.entries(rest).filter(([, value]) => value !== undefined)),
      );
      if (body.display_address === undefined && body.host !== undefined)
        host.display_address = body.host;
      ctx.save();
      return json(host);
    }),
    onDelete("/api/application/database-hosts/{host_id}", ({ params }) => {
      if (!admin()) return deny();
      const host = state().hosts.find((candidate) => candidate.id === params.host_id);
      if (host === undefined) return problem("not_found");
      if (host.database_count > 0) return problem("database_host_in_use");
      state().hosts = state().hosts.filter((candidate) => candidate.id !== host.id);
      ctx.save();
      return new Response(null, { status: 204 });
    }),
    onPost("/api/application/database-hosts/{host_id}/test", ({ params }) => {
      if (!admin()) return deny();
      const host = state().hosts.find((candidate) => candidate.id === params.host_id);
      if (host === undefined) return problem("not_found");
      return host.engine === "mysql"
        ? json({
            ok: false,
            engine: null,
            version: null,
            grant_escape: null,
            error_type: "urn:halvo:problem:database_host_unreachable",
          })
        : json({
            ok: true,
            engine: host.engine,
            version: host.version,
            grant_escape: host.grant_escape,
            error_type: null,
          });
    }),
    onGet("/api/application/servers/{server_id}/databases", ({ params }) => {
      if (!admin()) return deny();
      advanceDatabases(params.server_id);
      ctx.save();
      return json({ data: state().databases[params.server_id] ?? [] });
    }),
    onPost("/api/application/servers/{server_id}/databases", async ({ params, request }) => {
      if (!admin()) return deny();
      return createDatabase(params.server_id, await request.json());
    }),
    onDelete("/api/application/servers/{server_id}/databases/{database_id}", ({ params }) => {
      if (!admin()) return deny();
      return remove(params.server_id, params.database_id);
    }),
    onPost(
      "/api/application/servers/{server_id}/databases/{database_id}/password",
      ({ params }) => {
        if (!admin()) return deny();
        return rotate(params.server_id, params.database_id);
      },
    ),
    onGet(
      "/api/application/servers/{server_id}/databases/{database_id}/operations/{operation_id}",
      ({ params }) => {
        if (!admin()) return deny();
        return operationOf(params.server_id, params.database_id, params.operation_id);
      },
    ),
    onGet("/api/application/databases/orphaned", () => {
      if (!admin()) return deny();
      return json({ data: state().orphans, next_cursor: null });
    }),
    onPost("/api/application/databases/orphaned/{database_id}/cleanup", ({ params }) => {
      if (!admin()) return deny();
      const orphan = state().orphans.find((candidate) => candidate.id === params.database_id);
      if (orphan === undefined) return problem("not_found");
      if (orphan.current_operation_id !== null) return problem("database_busy");
      orphan.cleanup_attempts += 1;
      orphan.last_cleanup_at = ctx.now();
      const operation = makeOperation({
        id: ctx.nextId("dbo"),
        database_id: orphan.id,
        kind: "delete",
        state: "failed",
        phase: "none",
        error_type: "urn:halvo:problem:database_host_unreachable",
        finished_at: ctx.now(),
      });
      ctx.save();
      return json(operation, 202);
    }),
    onDelete("/api/application/databases/orphaned/{database_id}", ({ params }) => {
      if (!admin()) return deny();
      state().orphans = state().orphans.filter((candidate) => candidate.id !== params.database_id);
      ctx.save();
      return new Response(null, { status: 204 });
    }),
  ];
}
