// TASK-0609: schedules of a server owner on the real panel and daemon.
//
// What only the real stack shows: a delete_files task removes exactly its
// paths from the node's disk and none once its author lost the right to delete
// files, an exported schedule does its work on another server and leaves the
// first one alone, and the task limit of the instance holds on every way in.
// The due dispatch, offsets and only_when_online are sched-flow.spec.ts; here
// every run is started by hand, so no clock is involved.

import type { Page } from "@playwright/test";
import { filesToken, fsFetch, listEntries, q } from "../harness/files.ts";
import { expect, type Session, test } from "../harness/fixtures.ts";
import { ok } from "../harness/network.ts";
import {
  adminSession,
  answer,
  cleanUp,
  consoleLines,
  inviteSubuser,
  onNodeDisk,
  ownerSession,
  readyServer,
  type Schemas,
  startServer,
  subuserSession,
  url,
} from "../tools/parity-v1/stack.ts";

type Schedule = Schemas["Schedule"];
type ScheduleRun = Schemas["ScheduleRun"];

const ENDED = new Set<ScheduleRun["state"]>(["succeeded", "failed"]);
const AUTHORITY_LOST = "urn:halvo:problem:schedule_authority_lost";
const SETTINGS = "/api/application/settings";
const TASK_LIMIT = "schedules.task_limit";

const made: string[] = [];

const schedulesPath = (server: string, rest = "") =>
  `/api/client/servers/${server}/schedules${rest}`;

async function put(page: Page, server: string, files: readonly string[]): Promise<void> {
  const token = await filesToken(page, url(), server, "write");
  const directories = new Set(files.filter((f) => f.includes("/")).map((f) => f.split("/")[0]));
  for (const path of directories) {
    const res = await fsFetch(token, "/directories", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ path }),
    });
    expect(res.status, `create ${path}`).toBe(201);
  }
  for (const path of files) {
    const res = await fsFetch(token, `/content?path=${q(path)}&mode=create`, {
      method: "PUT",
      headers: { "Content-Type": "application/octet-stream" },
      body: `${path}\n`,
    });
    expect(res.status, `write ${path}`).toBe(201);
  }
}

/** Starts the schedule by hand and waits until its run has ended. */
async function runNow(session: Session, server: string, schedule: string): Promise<ScheduleRun> {
  const started = await ok<ScheduleRun>(
    session.page,
    url(),
    "POST",
    schedulesPath(server, `/${schedule}/execute`),
    202,
  );
  expect(started.kind).toBe("manual");
  let run = started;
  await expect
    .poll(
      async () => {
        const runs = await ok<Schemas["ScheduleRunList"]>(
          session.page,
          url(),
          "GET",
          schedulesPath(server, `/${schedule}/runs`),
          200,
        );
        run = runs.data.find((r) => r.id === started.id) ?? run;
        return ENDED.has(run.state);
      },
      {
        message: `run ${started.id} ends`,
        timeout: 90_000,
        intervals: [250, 500, 1000],
      },
    )
    .toBe(true);
  return run;
}

const paused = (name: string, tasks: Schemas["TaskCreate"][]): Schemas["ScheduleCreate"] => ({
  name,
  cron: "0 4 * * *",
  timezone: "Europe/Berlin",
  active: false,
  only_when_online: false,
  tasks,
});

const types = (sequence: number, command: string): Schemas["TaskCreate"] => ({
  sequence,
  action: "command",
  payload: { command },
  offset_seconds: 0,
});

const deletes = (sequence: number, ...paths: string[]): Schemas["TaskCreate"] => ({
  sequence,
  action: "delete_files",
  payload: { delete_files: paths },
  offset_seconds: 0,
});

test.afterAll(async ({ openSession }) => {
  await cleanUp(await adminSession(openSession, "owner-schedules-clean"), {
    servers: made,
  });
});

test("a delete task removes its paths from the node and nothing beside them", async ({
  openSession,
}) => {
  const admin = await adminSession(openSession, "owner-schedules-delete-admin");
  const owner = await ownerSession(openSession, "owner-schedules-delete");
  const id = await readyServer(admin, "parity-schedules-delete");
  made.push(id);
  await put(owner.page, id, [
    "logs/old.log",
    "logs/new.log",
    "cache/a.bin",
    "cache/b.bin",
    "cache.txt",
    "log*",
  ]);

  const schedule = await ok<Schedule>(
    owner.page,
    url(),
    "POST",
    schedulesPath(id),
    201,
    // "log*" is a file of that very name: a path is literal, never a pattern.
    paused("Tidy up", [deletes(1, "logs/old.log", "cache", "log*")]),
  );

  await test.step("the run deletes the file, the folder and the literal name", async () => {
    const run = await runNow(owner, id, schedule.id);
    expect(run.steps, JSON.stringify(run)).toMatchObject([
      { sequence: 1, state: "succeeded", error_type: null },
    ]);
    expect(
      Object.fromEntries(
        await Promise.all(
          ["logs/old.log", "logs/new.log", "cache", "cache.txt", "log*"].map(async (path) => [
            path,
            await onNodeDisk(id, path),
          ]),
        ),
      ),
      "what is left on the node's disk",
    ).toEqual({
      "logs/old.log": false,
      "logs/new.log": true,
      cache: false,
      "cache.txt": true,
      "log*": false,
    });
  });

  await test.step("a second run with nothing left to delete still succeeds", async () => {
    expect((await runNow(owner, id, schedule.id)).state).toBe("succeeded");
  });
});

test("a delete task stops working once its author may not delete files", async ({
  openSession,
}) => {
  const admin = await adminSession(openSession, "owner-schedules-author-admin");
  const owner = await ownerSession(openSession, "owner-schedules-author-owner");
  const subuser = await subuserSession(openSession, "owner-schedules-author-subuser");
  const id = await readyServer(admin, "parity-schedules-author");
  made.push(id);
  await put(owner.page, id, ["first.txt", "second.txt"]);
  const schedules = ["server.schedules.read", "server.schedules.create", "server.schedules.update"];
  const membership = await inviteSubuser(owner, id, [...schedules, "server.files.delete"]);

  const schedule = await ok<Schedule>(
    subuser.page,
    url(),
    "POST",
    schedulesPath(id),
    201,
    paused("Subuser tidies up", [deletes(1, "first.txt")]),
  );
  expect((await runNow(owner, id, schedule.id)).state).toBe("succeeded");

  await put(owner.page, id, ["first.txt"]);
  await ok(owner.page, url(), "PATCH", `/api/client/servers/${id}/subusers/${membership.id}`, 200, {
    permissions: schedules,
  });

  await test.step("the author can neither start it nor add such a task", async () => {
    expect(
      await answer(subuser, "POST", schedulesPath(id, `/${schedule.id}/execute`)),
    ).toMatchObject({ status: 403, code: "forbidden" });
    expect(
      await answer(
        subuser,
        "POST",
        schedulesPath(id),
        paused("Not allowed", [deletes(1, "second.txt")]),
      ),
    ).toMatchObject({ status: 403, code: "forbidden" });
  });

  await test.step("the owner's start runs it as its author: nothing is deleted", async () => {
    const run = await runNow(owner, id, schedule.id);
    expect(run).toMatchObject({
      state: "failed",
      steps: [{ sequence: 1, state: "failed", error_type: AUTHORITY_LOST }],
    });
    expect(await onNodeDisk(id, "first.txt")).toBe(true);
    const after = await ok<Schedule>(
      owner.page,
      url(),
      "GET",
      schedulesPath(id, `/${schedule.id}`),
      200,
    );
    expect(after.paused_reason).toBe("schedule_authority_lost");
  });
});

test("an exported schedule does the same work on another server", async ({ openSession }) => {
  const admin = await adminSession(openSession, "owner-schedules-export-admin");
  const owner = await ownerSession(openSession, "owner-schedules-export");
  const from = await readyServer(admin, "parity-schedules-from");
  made.push(from);
  const to = await readyServer(admin, "parity-schedules-to");
  made.push(to);
  await startServer(owner, from);
  await startServer(owner, to);

  const original = await ok<Schedule>(
    owner.page,
    url(),
    "POST",
    schedulesPath(from),
    201,
    paused("Nightly", [
      { ...types(1, "write nightly.bin 1"), continue_on_failure: true },
      { ...types(2, "nightly done"), offset_seconds: 1 },
    ]),
  );
  const document = await ok<Schemas["ScheduleDocument"]>(
    owner.page,
    url(),
    "GET",
    schedulesPath(from, `/${original.id}/export`),
    200,
  );
  expect(JSON.stringify(document), "no id of the source is in the file").not.toMatch(
    /(srv|usr|sch|tsk)_[0-9a-z]{26}/,
  );

  const copy = await ok<Schedule>(
    owner.page,
    url(),
    "POST",
    schedulesPath(to, "/import"),
    201,
    document,
  );
  const portable = (s: Schedule) => ({
    name: s.name,
    cron: s.cron,
    timezone: s.timezone,
    active: s.active,
    only_when_online: s.only_when_online,
    tasks: s.tasks.map((t) => [
      t.sequence,
      t.action,
      t.payload,
      t.offset_seconds,
      t.continue_on_failure,
    ]),
  });
  expect(portable(copy)).toEqual(portable(original));
  expect(copy.id).not.toBe(original.id);

  expect((await runNow(owner, to, copy.id)).state).toBe("succeeded");
  const names = async (server: string) =>
    (await listEntries(await filesToken(owner.page, url(), server, "read"), ".")).entries.map(
      (e) => e.name,
    );
  await expect
    .poll(() => consoleLines(owner, to), {
      message: "both commands reached the other server",
      timeout: 30_000,
      intervals: [250, 500, 1000],
    })
    .toEqual(expect.arrayContaining(["write ok", "echo: nightly done"]));
  expect(await names(to)).toContain("nightly.bin");
  expect(await names(from), "the source did nothing").not.toContain("nightly.bin");
});

test("the task limit of the instance holds for new tasks and imports", async ({ openSession }) => {
  const admin = await adminSession(openSession, "owner-schedules-limit-admin");
  const owner = await ownerSession(openSession, "owner-schedules-limit");
  const id = await readyServer(admin, "parity-schedules-limit");
  made.push(id);
  const two = paused("Two tasks", [types(1, "say a"), types(2, "say b")]);
  const setLimit = (value: number | null) =>
    ok(admin.page, url(), "PATCH", SETTINGS, 200, {
      values: { [TASK_LIMIT]: value },
    });

  await setLimit(1);
  try {
    for (const [path, body] of [
      ["", two],
      ["/import", { format: "halvo.schedule.v1", schedule: two }],
    ] as const) {
      expect(await answer(owner, "POST", schedulesPath(id, path), body), path).toMatchObject({
        status: 409,
        code: "schedule_task_limit_reached",
      });
    }
    const one = await ok<Schedule>(
      owner.page,
      url(),
      "POST",
      schedulesPath(id),
      201,
      paused("One task", [types(1, "say a")]),
    );
    expect(
      await answer(owner, "POST", schedulesPath(id, `/${one.id}/tasks`), types(2, "say b")),
    ).toMatchObject({ status: 409, code: "schedule_task_limit_reached" });
  } finally {
    await setLimit(null);
  }
});
