// Fixtures for the SPEC-0007 pages (TASK-0065): schedules, runs, databases,
// database hosts, operations and orphans, typed from the generated client.
// Shared by the Vitest suites and the MSW-backed preview. Long German names
// and markup-like strings exercise reflow and T-B07.
import type {
  Database,
  DatabaseHost,
  DatabaseOperation,
  OrphanedDatabase,
} from "@/features/databases/database-model";
import type { Schedule, ScheduleRun, ScheduleTask } from "@/features/schedules/schedule-model";

const SERVER = "srv_01jd0000000000000000000001";
const NODE = "node_01jd0000000000000000000001";
export const OWNER_ID = "usr_01jd0000000000000000000001";

export function makeTask(overrides: Partial<ScheduleTask> = {}): ScheduleTask {
  return {
    id: "tsk_01jd0000000000000000000001",
    sequence: 1,
    action: "command",
    payload: { command: "say Neustart in 5 Minuten" },
    offset_seconds: 0,
    continue_on_failure: false,
    ...overrides,
  } as ScheduleTask;
}

export function makeSchedule(overrides: Partial<Schedule> = {}): Schedule {
  return {
    id: "sch_01jd0000000000000000000001",
    name: "Nightly restart",
    cron: "0 4 * * *",
    timezone: "Europe/Berlin",
    active: true,
    only_when_online: true,
    next_run_at: "2026-11-25T03:00:00Z",
    last_run_at: "2026-11-24T03:00:00Z",
    last_run_state: "succeeded",
    paused_reason: null,
    authority_user_id: OWNER_ID,
    tasks: [
      makeTask(),
      makeTask({
        id: "tsk_01jd0000000000000000000002",
        sequence: 2,
        action: "power",
        payload: { power: "restart" },
        offset_seconds: 300,
      }),
      makeTask({
        id: "tsk_01jd0000000000000000000003",
        sequence: 3,
        action: "backup",
        payload: { backup: { ignored: ["logs/", "cache/"] } },
        offset_seconds: 60,
        continue_on_failure: true,
      }),
    ],
    created_at: "2026-11-20T10:00:00Z",
    updated_at: "2026-11-23T10:00:00Z",
    ...overrides,
  };
}

/** One schedule per visible state: active, paused by authority loss, paused, running, empty. */
export function scheduleStates(): Schedule[] {
  return [
    makeSchedule(),
    makeSchedule({
      id: "sch_01jd0000000000000000000002",
      name: "Stündliche Sicherung der Hauptwelt mit sehr langem Namen für die Netzwerk-Community",
      cron: "0 * * * *",
      timezone: "UTC",
      active: false,
      only_when_online: false,
      next_run_at: null,
      last_run_state: "failed",
      paused_reason: "schedule_authority_lost",
      authority_user_id: "usr_01jd0000000000000000000005",
      tasks: [
        makeTask({
          id: "tsk_01jd0000000000000000000004",
          action: "backup",
          payload: { backup: {} },
        }),
      ],
    }),
    makeSchedule({
      id: "sch_01jd0000000000000000000003",
      name: "<b>Weekly</b> broadcast",
      cron: "30 18 * * 5",
      timezone: "America/New_York",
      active: false,
      only_when_online: false,
      next_run_at: null,
      last_run_at: null,
      last_run_state: null,
      tasks: [
        makeTask({
          id: "tsk_01jd0000000000000000000005",
          payload: { command: "say <script>alert(1)</script> Wochenende!" },
        }),
      ],
    }),
    makeSchedule({
      id: "sch_01jd0000000000000000000004",
      name: "Every 5 minutes",
      cron: "*/5 * * * *",
      timezone: "UTC",
      only_when_online: false,
      last_run_state: "running",
      next_run_at: "2026-11-24T10:05:00Z",
      last_run_at: "2026-11-24T10:00:00Z",
      tasks: [makeTask({ id: "tsk_01jd0000000000000000000006", payload: { command: "save-all" } })],
    }),
  ];
}

export function makeRun(overrides: Partial<ScheduleRun> = {}): ScheduleRun {
  return {
    id: "run_01jd0000000000000000000001",
    kind: "due",
    state: "succeeded",
    scheduled_for: "2026-11-24T03:00:00Z",
    started_at: "2026-11-24T03:00:02Z",
    finished_at: "2026-11-24T03:07:10Z",
    steps: [
      {
        sequence: 1,
        state: "succeeded",
        error_type: null,
        started_at: "2026-11-24T03:00:02Z",
        finished_at: "2026-11-24T03:00:02Z",
      },
      {
        sequence: 2,
        state: "succeeded",
        error_type: null,
        started_at: "2026-11-24T03:05:02Z",
        finished_at: "2026-11-24T03:05:40Z",
      },
      {
        sequence: 3,
        state: "succeeded",
        error_type: null,
        started_at: "2026-11-24T03:06:40Z",
        finished_at: "2026-11-24T03:07:10Z",
      },
    ],
    ...overrides,
  };
}

/** Runs in every state the history shows. */
export function runStates(): ScheduleRun[] {
  return [
    makeRun({
      id: "run_01jd0000000000000000000005",
      kind: "manual",
      state: "failed",
      scheduled_for: null,
      started_at: "2026-11-24T08:00:00Z",
      finished_at: "2026-11-24T08:00:05Z",
      steps: [
        {
          sequence: 1,
          state: "uncertain",
          error_type: "urn:halvo:problem:console_write_uncertain",
          started_at: "2026-11-24T08:00:00Z",
          finished_at: "2026-11-24T08:00:05Z",
        },
        { sequence: 2, state: "skipped", error_type: null, started_at: null, finished_at: null },
        { sequence: 3, state: "skipped", error_type: null, started_at: null, finished_at: null },
      ],
    }),
    makeRun({
      id: "run_01jd0000000000000000000004",
      state: "skipped_offline",
      started_at: null,
      finished_at: "2026-11-23T03:00:01Z",
      scheduled_for: "2026-11-23T03:00:00Z",
      steps: [],
    }),
    makeRun({
      id: "run_01jd0000000000000000000003",
      state: "failed",
      scheduled_for: "2026-11-22T03:00:00Z",
      steps: [
        {
          sequence: 1,
          state: "succeeded",
          error_type: null,
          started_at: "2026-11-22T03:00:01Z",
          finished_at: "2026-11-22T03:00:01Z",
        },
        {
          sequence: 2,
          state: "failed",
          error_type: "urn:halvo:problem:schedule_authority_lost",
          started_at: "2026-11-22T03:05:01Z",
          finished_at: "2026-11-22T03:05:01Z",
        },
        { sequence: 3, state: "skipped", error_type: null, started_at: null, finished_at: null },
      ],
    }),
    makeRun({
      id: "run_01jd0000000000000000000002",
      state: "skipped_missed",
      started_at: null,
      steps: [],
    }),
    // D66: the run ended when the schedule (or its server) was deleted; the
    // started step kept its effect, the rest never started.
    makeRun({
      id: "run_01jd0000000000000000000006",
      kind: "manual",
      state: "skipped_deleted",
      scheduled_for: null,
      started_at: "2026-11-20T12:00:00Z",
      finished_at: "2026-11-20T12:00:30Z",
      steps: [
        {
          sequence: 1,
          state: "succeeded",
          error_type: null,
          started_at: "2026-11-20T12:00:00Z",
          finished_at: "2026-11-20T12:00:01Z",
        },
        { sequence: 2, state: "skipped", error_type: null, started_at: null, finished_at: null },
      ],
    }),
    makeRun(),
  ];
}

export function makeDatabase(overrides: Partial<Database> = {}): Database {
  return {
    id: "db_01jd0000000000000000000001",
    host_id: "dbh_01jd0000000000000000000001",
    host_name: "MariaDB auf Knoten 1",
    host_address: "10.0.0.5",
    port: 3306,
    schema: "sq3h7k2mf_luckperms",
    username: "uq3h7k2mf_a1b2c3d4e5",
    remote: "%",
    max_connections: 0,
    state: "ready",
    error_type: null,
    current_operation_id: null,
    created_at: "2026-11-21T12:00:00Z",
    ...overrides,
  };
}

/** One database per visible state: ready, creating, rotating with a retry, failed. */
export function databaseStates(): Database[] {
  return [
    makeDatabase(),
    makeDatabase({
      id: "db_01jd0000000000000000000002",
      schema: "sq3h7k2mf_coreprotect_weltenbummler_archiv_2026",
      username: "uq3h7k2mf_f6g7h8i9j0",
      remote: "10.0.0.0/255.255.255.0",
      max_connections: 25,
      state: "rotating",
      current_operation_id: "dbo_01jd0000000000000000000002",
    }),
    makeDatabase({
      id: "db_01jd0000000000000000000003",
      schema: "sq3h7k2mf_plan",
      username: "uq3h7k2mf_k1l2m3n4o5",
      state: "failed",
      error_type: "urn:halvo:problem:database_host_unreachable",
    }),
  ];
}

export function makeOperation(overrides: Partial<DatabaseOperation> = {}): DatabaseOperation {
  return {
    id: "dbo_01jd0000000000000000000001",
    database_id: "db_01jd0000000000000000000001",
    kind: "create",
    state: "running",
    phase: "user_created",
    attempt: 1,
    error_type: null,
    next_attempt_at: null,
    created_at: "2026-11-24T10:00:00Z",
    finished_at: null,
    ...overrides,
  };
}

export function makeDatabaseHost(overrides: Partial<DatabaseHost> = {}): DatabaseHost {
  return {
    id: "dbh_01jd0000000000000000000001",
    name: "MariaDB auf Knoten 1",
    host: "10.0.0.5",
    port: 3306,
    display_address: "10.0.0.5",
    admin_user: "halvo_admin",
    max_databases: 50,
    tls_mode: "disabled",
    allow_private_network: true,
    node_ids: [NODE],
    container_access: [{ node_id: NODE, address: "10.0.0.5", port: 3306 }],
    has_password: true,
    engine: "mariadb",
    version: "10.11.9",
    grant_escape: "escaped",
    database_count: 3,
    created_at: "2026-11-20T09:00:00Z",
    ...overrides,
  };
}

export function makeOrphan(overrides: Partial<OrphanedDatabase> = {}): OrphanedDatabase {
  return {
    id: "db_01jd0000000000000000000099",
    host_id: "dbh_01jd0000000000000000000002",
    host_name: "Externer MySQL-Cluster im Rechenzentrum Frankfurt (Produktion)",
    schema: "s7x9w2k4p_altes_hub_netzwerk_statistiken",
    username: "u7x9w2k4p_z9y8x7w6v5",
    former_server_id: "srv_01jd0000000000000000000009",
    former_server_name: "Altes-Hub-Netzwerk-aus-der-Beta-Phase",
    orphaned_at: "2026-11-22T18:00:00Z",
    cleanup_attempts: 4,
    last_cleanup_at: "2026-11-24T09:00:00Z",
    last_error_type: "urn:halvo:problem:database_host_unreachable",
    current_operation_id: null,
    ...overrides,
  };
}

export const MOCK_SERVER_ID = SERVER;
