// SPEC-0007 AC-16 (TASK-0066): a `*/1 * * * *` schedule with command →
// restart → backup runs in order with its offsets; `only_when_online` skips a
// stopped server; authority loss pauses the schedule (D9, D37).
//
// Time is injected, never slept (task negative case 1): the panel of this
// suite (test/e2e/tools/schedpanel) reads the schedule service's clock from
// the harness. Each schedule is saved with that clock two to three minutes
// behind (harness/scheddb.ts lagFor), so its next_run_at lies in the real past; with the clock back on the wall
// clock the real River dispatcher finds it due on its next 15 s tick, and the
// run executes on wall-clock time with River-scheduled offsets. Waits are
// polls with explicit deadlines.

import type { components } from "../../../web/api-client/src/schema.ts";
import { backupPath } from "../harness/backups.ts";
import { daemonProblems } from "../harness/daemon.ts";
import { createServer, waitForInstallDone, waitForRuntime } from "../harness/eggs.ts";
import { entryNames, filesToken } from "../harness/files.ts";
import { expect, login, type Session, test } from "../harness/fixtures.ts";
import {
  call,
  clientServer,
  ok,
  powerAction,
  type Subuser,
  userId,
  waitForCoreServer,
} from "../harness/network.ts";
import { eggIdByName } from "../harness/resources.ts";
import { readState } from "../harness/run-state.ts";
import { MAX_LAG_SECONDS, savedInThePast } from "../harness/scheddb.ts";

type Schedule = components["schemas"]["Schedule"];
type ScheduleRun = components["schemas"]["ScheduleRun"];
type TaskCreate = components["schemas"]["TaskCreate"];
type Backup = components["schemas"]["Backup"];

const NATIVE_EGG_NAME = "Halvo test server";
const LIMITS = { memory_mib: 256, cpu_percent: 100, disk_mib: 1024 };
/** Offsets of the ordered flow (D4: delay after the previous step finished). */
const OFFSET_SECONDS = 5;
const TERMINAL = new Set([
  "succeeded",
  "failed",
  "skipped_overlap",
  "skipped_missed",
  "skipped_offline",
  "skipped_deleted",
]);
/** The subuser's grant: schedules plus every action of its schedule (D5). */
const SUBUSER_GRANT = [
  "server.schedules.read",
  "server.schedules.create",
  "server.schedules.update",
  "server.console.command",
  "server.power.restart",
];
const SUBUSER_REDUCED = SUBUSER_GRANT.filter((p) => p !== "server.power.restart");
const AUTHORITY_LOST = "urn:halvo:problem:schedule_authority_lost";

const nonce = () => Math.random().toString(36).slice(2, 10);
const schedulesPath = (server: string, schedule?: string) =>
  `/api/client/servers/${server}/schedules${schedule === undefined ? "" : `/${schedule}`}`;

const shared: { serverId?: string } = {};

function fromFlow(): string {
  if (shared.serverId === undefined) {
    throw new Error("serverId is missing: the setup step of the schedule flow failed");
  }
  return shared.serverId;
}

async function provisionServer(
  admin: Session,
  panelURL: string,
  ownerEmail: string,
  name: string,
  backupLimit: number,
): Promise<string> {
  const node = readState().nodeId;
  if (node === undefined) throw new Error("M1 did not enroll the node");
  const body = {
    name,
    node_id: node,
    egg_id: await eggIdByName(admin.page, NATIVE_EGG_NAME),
    owner_id: await userId(admin.page, panelURL, ownerEmail),
    limits: LIMITS,
    backup_limit: backupLimit,
  };
  const { id } = await createServer(admin, panelURL, body);
  const installed = await waitForInstallDone(admin.page, id, 120_000);
  expect(installed.server.provisioning).toBe("ready");
  return id;
}

/** Saves a schedule with the clock behind; its first slot is due in the real past. */
async function createDueSchedule(
  session: Session,
  panelURL: string,
  server: string,
  body: components["schemas"]["ScheduleCreate"],
): Promise<Schedule> {
  const created = await savedInThePast(() =>
    ok<Schedule>(session.page, panelURL, "POST", schedulesPath(server), 201, body),
  );
  expect(created.cron).toBe("*/1 * * * *");
  expect(created.next_run_at, "D6: next_run_at is computed at save time").not.toBeNull();
  const due = Date.parse(created.next_run_at as string);
  // The injected clock: the slot is in the real past, at most the lag old.
  expect(due, "next_run_at from the injected clock lies in the real past").toBeLessThanOrEqual(
    Date.now(),
  );
  expect(due).toBeGreaterThan(Date.now() - MAX_LAG_SECONDS * 1000);
  return created;
}

/** Polls the run list until the schedule's first due run is reserved, then until it ends. */
async function firstDueRun(
  session: Session,
  panelURL: string,
  server: string,
  schedule: string,
  onReserved: () => Promise<void>,
): Promise<ScheduleRun> {
  const runs = () =>
    ok<components["schemas"]["ScheduleRunList"]>(
      session.page,
      panelURL,
      "GET",
      `${schedulesPath(server, schedule)}/runs`,
      200,
    );
  const first = (list: ScheduleRun[]) =>
    list
      .filter((r) => r.kind === "due")
      .sort((a, b) => Date.parse(a.scheduled_for ?? "") - Date.parse(b.scheduled_for ?? ""))[0];
  let run: ScheduleRun | undefined;
  // The dispatcher runs every 15 s (D6); 60 s covers several ticks.
  await expect
    .poll(
      async () => {
        run = first((await runs()).data);
        return run !== undefined;
      },
      {
        message: `schedule ${schedule}: the due slot is dispatched`,
        timeout: 60_000,
        intervals: [500, 1000],
      },
    )
    .toBe(true);
  // Pause the schedule as soon as its first run exists, so the next real
  // minute does not start another one. D37: the running run keeps its
  // frozen snapshot; the edit affects only later runs.
  await onReserved();
  const id = (run as ScheduleRun).id;
  await expect
    .poll(
      async () => {
        run = (await runs()).data.find((r) => r.id === id);
        return run !== undefined && TERMINAL.has(run.state);
      },
      { message: `run ${id} ends`, timeout: 4 * 60_000, intervals: [500, 1000, 2000] },
    )
    .toBe(true);
  return run as ScheduleRun;
}

const pause =
  (session: Session, panelURL: string, server: string, schedule: string) => async () => {
    await ok<Schedule>(session.page, panelURL, "PATCH", schedulesPath(server, schedule), 200, {
      active: false,
    });
  };

test.describe.configure({ mode: "serial" });

// AC: SPEC-0007 AC-16
test("AC-16 setup: a running server of the owner with a node-local backup target", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(6 * 60_000);
  const url = state.panelURL;
  const node = readState().nodeId;
  if (node === undefined) throw new Error("M1 did not enroll the node");
  const admin = await openSession("sched-setup-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const owner = await openSession("sched-setup-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");
  const target = await ok<components["schemas"]["BackupTarget"]>(
    admin.page,
    url,
    "POST",
    "/api/application/backup-targets",
    201,
    { name: "E2E schedules", kind: "node_local" },
  );
  const bound = await admin.page.request.put(`/api/application/nodes/${node}/backup-target`, {
    headers: { Origin: url },
    data: { target_id: target.id },
  });
  expect(bound.status(), "bind the node-local target").toBe(200);
  // The schedule's backup task needs a slot (SPEC-0006 D18).
  const id = await provisionServer(admin, url, state.owner.email, "e2e-sched", 5);
  expect(await powerAction(owner.page, url, id, "start")).toMatchObject({ status: 202 });
  await waitForRuntime(owner.page, id, "running", 120_000);
  shared.serverId = id;
});

// AC: SPEC-0007 AC-16
test("AC-16: */1 command → restart → backup runs in order with its offsets", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(8 * 60_000);
  const url = state.panelURL;
  const id = fromFlow();
  const owner = await openSession("sched-order-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");
  const marker = `sched-${nonce()}.txt`;
  const backupsBefore = (
    await ok<{ data: Backup[] }>(owner.page, url, "GET", backupPath(id), 200)
  ).data.map((b) => b.id);
  const restartBefore = (await clientServer(owner.page, url, id)).last_command?.id ?? null;
  const tasks: TaskCreate[] = [
    {
      sequence: 1,
      action: "command",
      payload: { command: `write ${marker} 0` },
      offset_seconds: 0,
    },
    { sequence: 2, action: "power", payload: { power: "restart" }, offset_seconds: OFFSET_SECONDS },
    {
      sequence: 3,
      action: "backup",
      payload: { backup: { ignored: [] } },
      offset_seconds: OFFSET_SECONDS,
    },
  ];
  const schedule = await createDueSchedule(owner, url, id, {
    name: "E2E ordered",
    cron: "*/1 * * * *",
    timezone: "UTC",
    active: true,
    only_when_online: true,
    tasks,
  });
  const run = await firstDueRun(owner, url, id, schedule.id, pause(owner, url, id, schedule.id));

  await test.step("the run succeeded with every step in sequence order", async () => {
    expect(
      run.state,
      `${JSON.stringify(run.steps)}; daemon log:\n${run.state === "succeeded" ? "" : daemonProblems(id)}`,
    ).toBe("succeeded");
    expect(run.steps.map((s) => [s.sequence, s.state, s.error_type])).toEqual([
      [1, "succeeded", null],
      [2, "succeeded", null],
      [3, "succeeded", null],
    ]);
  });

  await test.step("each step started its offset after the previous one finished", async () => {
    const [one, two, three] = run.steps.map((s) => ({
      started: Date.parse(s.started_at ?? ""),
      finished: Date.parse(s.finished_at ?? ""),
    }));
    for (const s of [one, two, three]) {
      expect(Number.isFinite(s?.started) && Number.isFinite(s?.finished)).toBe(true);
    }
    expect(one?.started ?? 0).toBeGreaterThanOrEqual(Date.parse(run.started_at ?? ""));
    // D4: offset = delay after the previous step finished; River's
    // scheduled-at and the panel clock may differ by a few milliseconds.
    expect((two?.started ?? 0) - (one?.finished ?? 0)).toBeGreaterThanOrEqual(
      OFFSET_SECONDS * 1000 - 250,
    );
    expect((three?.started ?? 0) - (two?.finished ?? 0)).toBeGreaterThanOrEqual(
      OFFSET_SECONDS * 1000 - 250,
    );
  });

  await test.step("the effects happened: file, restart, backup", async () => {
    // Step 1 wrote the marker through SendConsoleCommand (D11).
    const token = await filesToken(owner.page, url, id, "read");
    expect(await entryNames(token, ".")).toContain(marker);
    // Step 2 restarted the server with the power command service (D8).
    const after = await waitForCoreServer(
      owner.page,
      url,
      id,
      "running after the scheduled restart",
      (s) => s.runtime_state === "running" && s.last_command?.id !== restartBefore,
      120_000,
    );
    expect(after.last_command).toMatchObject({ action: "restart", status: "succeeded" });
    // Step 3 created exactly one backup (D8: created and succeeded or running).
    const backups = (await ok<{ data: Backup[] }>(owner.page, url, "GET", backupPath(id), 200))
      .data;
    const created = backups.filter((b) => !backupsBefore.includes(b.id));
    expect(created.length, "one scheduled backup").toBe(1);
    expect(["succeeded", "running"]).toContain(created[0]?.state);
  });

  await test.step("D6: next_run_at moved on before the run; the schedule recorded the result", async () => {
    const saved = await ok<Schedule>(owner.page, url, "GET", schedulesPath(id, schedule.id), 200);
    expect(saved.active, "paused by the flow after the first run").toBe(false);
    expect(saved.last_run_state).toBe("succeeded");
    expect(Date.parse(saved.next_run_at ?? "")).toBeGreaterThan(
      Date.parse(run.scheduled_for ?? ""),
    );
  });
});

// AC: SPEC-0007 AC-16
test("AC-16: only_when_online skips a stopped server", async ({ run: state, openSession }) => {
  test.setTimeout(6 * 60_000);
  const url = state.panelURL;
  const id = fromFlow();
  const owner = await openSession("sched-offline-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");
  expect(await powerAction(owner.page, url, id, "stop")).toMatchObject({ status: 202 });
  await waitForRuntime(owner.page, id, "offline", 120_000);
  const marker = `offline-${nonce()}.txt`;
  const schedule = await createDueSchedule(owner, url, id, {
    name: "E2E only when online",
    cron: "*/1 * * * *",
    timezone: "UTC",
    active: true,
    only_when_online: true,
    tasks: [
      {
        sequence: 1,
        action: "command",
        payload: { command: `write ${marker} 0` },
        offset_seconds: 0,
      },
    ],
  });
  const run = await firstDueRun(owner, url, id, schedule.id, pause(owner, url, id, schedule.id));
  expect(run.state, JSON.stringify(run.steps)).toBe("skipped_offline");
  expect(run.steps.every((s) => s.state !== "succeeded")).toBe(true);
  expect((await clientServer(owner.page, url, id)).runtime_state).toBe("offline");
  const token = await filesToken(owner.page, url, id, "read");
  expect(await entryNames(token, ".")).not.toContain(marker);
});

// AC: SPEC-0007 AC-16
test("AC-16: authority loss fails the step and pauses the schedule (D9, D37)", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(8 * 60_000);
  const url = state.panelURL;
  const admin = await openSession("sched-authority-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const owner = await openSession("sched-authority-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");
  const sub = await openSession("sched-authority-subuser", { access: "nonPrivileged" });
  await login(sub, state.subuser, "subuser-password");
  // Schedule creation allows two saves per server per minute on the injected
  // clock. The ordered and offline cases can spend both slots in one minute,
  // so run the subuser's save against its own server.
  const id = await provisionServer(admin, url, state.owner.email, "e2e-sched-authority", 0);
  expect(await powerAction(owner.page, url, id, "start")).toMatchObject({ status: 202 });
  await waitForRuntime(owner.page, id, "running", 120_000);
  const invited = await ok<Subuser>(
    owner.page,
    url,
    "POST",
    `/api/client/servers/${id}/subusers`,
    201,
    {
      email: state.subuser.email,
      permissions: SUBUSER_GRANT,
    },
  );
  const first = `authority-${nonce()}.txt`;
  const after = `after-${nonce()}.txt`;
  const commandBefore = (await clientServer(owner.page, url, id)).last_command?.id ?? null;

  const schedule = await savedInThePast(async () => {
    // D9: the saving subuser becomes the schedule's authority.
    const saved = await ok<Schedule>(sub.page, url, "POST", schedulesPath(id), 201, {
      name: "E2E authority",
      cron: "*/1 * * * *",
      timezone: "UTC",
      active: true,
      only_when_online: true,
      tasks: [
        {
          sequence: 1,
          action: "command",
          payload: { command: `write ${first} 0` },
          offset_seconds: 0,
        },
        // continue_on_failure does not survive authority loss (D37).
        {
          sequence: 2,
          action: "power",
          payload: { power: "restart" },
          offset_seconds: 0,
          continue_on_failure: true,
        },
        {
          sequence: 3,
          action: "command",
          payload: { command: `write ${after} 0` },
          offset_seconds: 0,
        },
      ],
    });
    expect(saved.authority_user_id).toBe(await userId(admin.page, url, state.subuser.email));
    // The owner takes server.power.restart away before the slot is due.
    const reduced = await call<Subuser>(
      owner.page,
      url,
      "PATCH",
      `/api/client/servers/${id}/subusers/${invited.id}`,
      {
        permissions: SUBUSER_REDUCED,
      },
    );
    expect(reduced.status, "subuser reduction").toBe(200);
    expect(Date.parse(saved.next_run_at ?? "")).toBeLessThanOrEqual(Date.now());
    return saved;
  });

  const run = await firstDueRun(owner, url, id, schedule.id, async () => undefined);
  await test.step("the restart step failed with schedule_authority_lost; nothing after it ran", async () => {
    expect(run.state, JSON.stringify(run.steps)).toBe("failed");
    const bySeq = new Map(run.steps.map((s) => [s.sequence, s]));
    // The authority still holds server.console.command: step 1 ran.
    expect(bySeq.get(1)?.state).toBe("succeeded");
    expect(bySeq.get(2)).toMatchObject({ state: "failed", error_type: AUTHORITY_LOST });
    expect(bySeq.get(3)?.state).not.toBe("succeeded");
    const token = await filesToken(owner.page, url, id, "read");
    const names = await entryNames(token, ".");
    expect(names).toContain(first);
    expect(names, "no step after the authority loss").not.toContain(after);
  });

  await test.step("the schedule is paused with the reason; no restart was queued", async () => {
    const saved = await ok<Schedule>(owner.page, url, "GET", schedulesPath(id, schedule.id), 200);
    expect({ active: saved.active, paused_reason: saved.paused_reason }).toEqual({
      active: false,
      paused_reason: "schedule_authority_lost",
    });
    const server = await clientServer(owner.page, url, id);
    expect(server.runtime_state).toBe("running");
    expect(server.last_command?.id ?? null, "no power command after the loss").toBe(commandBefore);
  });

  // Release the running container before another repeat starts.
  expect(await powerAction(owner.page, url, id, "stop")).toMatchObject({ status: 202 });
  await waitForRuntime(owner.page, id, "offline", 120_000);
});
