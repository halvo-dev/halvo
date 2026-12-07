// SPEC-0005 AC-38 and AC-39 (TASK-0046): the lifecycle flow end to end, real
// panel, root daemon, Docker and PostgreSQL. Runs last of the SPEC-0005
// projects: it deletes its server.
//
// - Setup: a lifecycle egg derived from the native egg at run time
//   with a `write` variable and a hidden one, both rendered into argv; a
//   server of the owner with a hidden value of the run; a subuser that may
//   only rename. The owner's effective command line shows the write value
//   and the hidden one `[redacted]` (AC-39: the owner's and the subuser's
//   sessions are non-privileged, their recordings are scanned for the
//   hidden value before redaction, harness/fixtures.ts).
// - Rename by the subuser with `settings.rename`; a startup variable change
//   by the owner (hidden variables are not on the startup page, D27).
// - The admin suspends → start is refused, the owner's console closes; the
//   owner sees the banner; unsuspend, no start.
// - Start; the owner changes the write variable on the running server;
//   restart → exactly that command succeeds, a new container runs the new
//   value at the changed generation.
// - The admin deletes → gone from both users' lists, no container and no
//   data directory on the node.

import { randomBytes } from "node:crypto";
import {
  HIDDEN_VAR,
  existsOnNode,
  lifecycleTestEgg,
  MOTD_VAR,
  RENAME_GRANT,
  serverContainers,
  serverDataDir,
} from "../harness/coreops.ts";
import {
  confirmPreview,
  createServer,
  importPreview,
  type ServerCreate,
  waitForInstallDone,
  waitForRuntime,
} from "../harness/eggs.ts";
import {
  expect,
  expectNoAxeViolations,
  login,
  type Session,
  type SessionOptions,
  test,
} from "../harness/fixtures.ts";
import {
  clientServer,
  consoleClosed,
  listServers,
  ok,
  openConsoleSocket,
  powerAction,
  powerCommand,
  refused,
  type Subuser,
  userId,
  waitForCommand,
  waitForCoreServer,
} from "../harness/network.ts";
import { type RunState, readState, registerSecret, secretValue } from "../harness/run-state.ts";
import { consoleReady, coreUi, openDiagnostics, resources, routes } from "../harness/ui.ts";

// Not serial: each test finds the server by name, so one failing step (for
// example a restart) does not hide the suspension and deletion checks.

const EGG_NAME = "Halvo core-ops lifecycle server";
const SERVER_NAME = "e2e-core-lifecycle";
const RENAMED = "e2e-core-lifecycle-renamed";
// TASK-0264: a failed test's worker teardown sweeps the node
// (harness/cleanup.ts), so the sweep keeps the lifecycle server for the
// remaining tests; AC-38 deletes it, and if that fails the sweep after the
// next project (features) does. The network flow's server stays for
// core-network-restart.
test.use({ keepServers: ["e2e-core-network", SERVER_NAME, RENAMED] });
const LIMITS = { memory_mib: 256, cpu_percent: 100, disk_mib: 1024 };
const HIDDEN_LABEL = "hidden-variable-core";
/** The write value the restart test sets on the running server. */
const RESTART_MOTD = "third";
/** S-03: the suspension ends the owner's console within this time (AC-38 asks only "closes"). */
const REVOCATION_BOUND_MS = 5_000;

/** The lifecycle server, by its name before or after the rename, from the owner's list. */
async function lifecycleId(owner: Session, panelURL: string): Promise<string> {
  const found = (await listServers(owner.page, panelURL)).find(
    (s) => s.name === SERVER_NAME || s.name === RENAMED,
  );
  if (found === undefined) {
    throw new Error("no lifecycle server: the setup test did not create it");
  }
  return found.id;
}

function nodeId(): string {
  const id = readState().nodeId;
  if (id === undefined) {
    throw new Error("no node in the run state: the M1 flow did not enroll one");
  }
  return id;
}

const argvOf = (s: { effective_startup?: { argv: string[] } | null }) =>
  s.effective_startup?.argv ?? [];

// AC: SPEC-0005 AC-38
// AC: SPEC-0005 AC-39
test("AC-38, AC-39 setup: a lifecycle server with a hidden value; the owner sees it redacted", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(10 * 60_000);
  const url = state.panelURL;
  registerSecret(HIDDEN_LABEL, randomBytes(18).toString("base64url"));
  const admin = await openSession("core-lifecycle-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const owner = await openSession("core-lifecycle-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");

  let eggId = "";
  await test.step("the admin imports the lifecycle egg", async () => {
    const preview = await importPreview(admin.page, {
      paste: JSON.stringify(lifecycleTestEgg(EGG_NAME), null, 2),
    });
    expect(preview.error_count, JSON.stringify(preview.issues)).toBe(0);
    eggId = (await confirmPreview(admin.page)).id;
  });

  await test.step("a server of the owner with the hidden value; the owner invites a renamer", async () => {
    const body: ServerCreate = {
      name: SERVER_NAME,
      node_id: nodeId(),
      egg_id: eggId,
      owner_id: await userId(admin.page, url, state.owner.email),
      limits: LIMITS,
      // The hidden value is typed outside the trace (S-13).
      variables: [{ env_name: HIDDEN_VAR, value: secretValue(HIDDEN_LABEL) }],
    };
    const { id } = await admin.untraced(() => createServer(admin, url, body));
    await waitForInstallDone(admin.page, id, 120_000);
    const sub = await ok<Subuser>(
      owner.page,
      url,
      "POST",
      `/api/client/servers/${id}/subusers`,
      201,
      {
        email: state.subuser.email,
        permissions: RENAME_GRANT,
      },
    );
    expect(sub.permissions).toEqual(RENAME_GRANT);
  });
  const id = await lifecycleId(owner, url);

  await test.step("AC-39: the owner's command line shows the write value and the hidden one redacted", async () => {
    expect(await powerAction(owner.page, url, id, "start")).toMatchObject({ status: 202 });
    await waitForRuntime(owner.page, id, "running", 120_000);
    const server = await waitForCoreServer(
      owner.page,
      url,
      id,
      "effective startup reported",
      (s) => argvOf(s).length > 0,
      60_000,
    );
    expect(argvOf(server)).toContain("motd=first");
    expect(argvOf(server)).toContain("hidden=[redacted]");
    await owner.page.goto(routes.server(id));
    await consoleReady(owner.page);
    await openDiagnostics(owner.page);
    await expect(resources(owner.page).effectiveCommandLine).toBeVisible();
    await expect(owner.page.getByText("hidden=[redacted]").first()).toBeVisible();
    // The owner's trace and HAR are scanned for the value when the session closes.
  });
});

/** The three sessions of one lifecycle test. */
async function sessions(
  openSession: (name: string, o: SessionOptions) => Promise<Session>,
  state: RunState,
  tag: string,
) {
  const admin = await openSession(`core-lifecycle-${tag}-admin`, { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const owner = await openSession(`core-lifecycle-${tag}-owner`, { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");
  const sub = await openSession(`core-lifecycle-${tag}-subuser`, { access: "nonPrivileged" });
  await login(sub, state.subuser, "subuser-password");
  return { admin, owner, sub };
}

// AC: SPEC-0005 AC-38
test("AC-38: a subuser with settings.rename renames; the owner changes a startup variable", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(10 * 60_000);
  const url = state.panelURL;
  const { owner, sub } = await sessions(openSession, state, "settings");
  const id = await lifecycleId(owner, url);

  await test.step("the subuser with settings.rename renames the server", async () => {
    const result = await ok<{ name: string }>(
      sub.page,
      url,
      "PATCH",
      `/api/client/servers/${id}/settings`,
      200,
      {
        name: RENAMED,
      },
    );
    expect(result.name).toBe(RENAMED);
    expect((await listServers(owner.page, url)).find((s) => s.id === id)?.name).toBe(RENAMED);
    expect((await listServers(sub.page, url)).find((s) => s.id === id)?.name).toBe(RENAMED);
    // Only the rename was granted.
    expect(
      await refused(sub.page, url, "POST", `/api/client/servers/${id}/reinstall`),
    ).toMatchObject({
      status: 403,
      code: "forbidden",
    });
  });

  await test.step("the owner changes the write variable; the hidden one is not on the startup page", async () => {
    const startup = await ok<{ variables: Array<{ env_name: string; value: string }> }>(
      owner.page,
      url,
      "GET",
      `/api/client/servers/${id}/startup`,
      200,
    );
    // D27: hidden variables are omitted entirely.
    expect(startup.variables.map((v) => v.env_name)).toEqual([MOTD_VAR]);
    expect(
      await refused(owner.page, url, "PATCH", `/api/client/servers/${id}/startup`, {
        variables: { [HIDDEN_VAR]: "overwrite" },
      }),
    ).toMatchObject({ status: 403, code: "forbidden", pointer: `/variables/${HIDDEN_VAR}` });
    await ok(owner.page, url, "PATCH", `/api/client/servers/${id}/startup`, 200, {
      variables: { [MOTD_VAR]: "second" },
    });
    expect((await clientServer(owner.page, url, id)).config_pending_restart).toBe(true);
  });
});

// AC: SPEC-0005 AC-38
test("AC-38: the admin suspends: start is refused and the owner's console closes", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(5 * 60_000);
  const url = state.panelURL;
  const { admin, owner } = await sessions(openSession, state, "suspend");
  const id = await lifecycleId(owner, url);
  await owner.page.goto(routes.servers);
  await openConsoleSocket(owner.page, id, "suspend");
  const res = await admin.page.request.post(`/api/application/servers/${id}/suspension`, {
    headers: { Origin: url },
    data: { suspended: true },
  });
  const suspendedAt = Date.now();
  expect(res.status(), "suspend").toBe(200);
  const closed = await consoleClosed(owner.page, "suspend");
  expect(closed.errorCode).toBe("session_revoked");
  expect(closed.at - suspendedAt).toBeLessThanOrEqual(REVOCATION_BOUND_MS);
  await waitForCoreServer(
    owner.page,
    url,
    id,
    "suspended and stopped",
    (s) => s.suspended === true && s.runtime_state === "offline",
    120_000,
  );
  expect(await powerAction(owner.page, url, id, "start")).toMatchObject({
    status: 409,
    code: "server_suspended",
  });
});

// AC: SPEC-0005 AC-38
test("AC-38: the owner sees the suspended banner", async ({ run: state, openSession }) => {
  const owner = await openSession("core-lifecycle-banner-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");
  const id = await lifecycleId(owner, state.panelURL);
  expect(
    (await clientServer(owner.page, state.panelURL, id)).suspended,
    "suspended by the previous test",
  ).toBe(true);
  await owner.page.goto(routes.server(id));
  await expect(coreUi(owner.page).suspendedBanner).toBeVisible({ timeout: 30_000 });
  await expectNoAxeViolations(owner.page, "suspended server page");
});

// AC: SPEC-0005 AC-38
test("AC-38: the admin unsuspends: no automatic start", async ({ run: state, openSession }) => {
  const url = state.panelURL;
  const { admin, owner } = await sessions(openSession, state, "unsuspend");
  const id = await lifecycleId(owner, url);
  await test.step("unsuspend: no automatic start", async () => {
    await ok(admin.page, url, "POST", `/api/application/servers/${id}/suspension`, 200, {
      suspended: false,
    });
    const server = await clientServer(owner.page, url, id);
    expect(server.suspended).toBe(false);
    expect(server.runtime_state).toBe("offline");
  });
});

// AC: SPEC-0005 AC-38
test("AC-38: a restart of the running server applies the startup change", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(5 * 60_000);
  const url = state.panelURL;
  const owner = await openSession("core-lifecycle-restart-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");
  const id = await lifecycleId(owner, url);

  // The start below applies the value of the settings test (motd=second);
  // the change this test proves is made only once the server runs.
  const running = await test.step("start: the server runs with the current value", async () => {
    await waitForCommand(
      owner.page,
      url,
      id,
      await powerCommand(owner.page, url, id, "start"),
      120_000,
    );
    await waitForRuntime(owner.page, id, "running", 120_000);
    return waitForCoreServer(
      owner.page,
      url,
      id,
      "running with the current value",
      (s) =>
        s.runtime_state === "running" &&
        s.config_pending_restart === false &&
        argvOf(s).includes("motd=second"),
      60_000,
    );
  });
  const before = {
    generation: running.generation ?? 0,
    observedAt: Date.parse(running.effective_startup?.observed_at ?? ""),
    containers: await serverContainers(id),
  };
  expect(before.containers, "one container of the running server").toHaveLength(1);

  const changed =
    await test.step("the owner changes the write variable on the running server", async () => {
      await ok(owner.page, url, "PATCH", `/api/client/servers/${id}/startup`, 200, {
        variables: { [MOTD_VAR]: RESTART_MOTD },
      });
      const server = await clientServer(owner.page, url, id);
      expect(server.config_pending_restart, "pending until the restart").toBe(true);
      expect(server.generation ?? 0, "the change bumps the generation").toBeGreaterThan(
        before.generation,
      );
      // Not applied yet: the running process still has the old value.
      expect(argvOf(server)).toContain("motd=second");
      expect(argvOf(server)).not.toContain(`motd=${RESTART_MOTD}`);
      return server;
    });

  await test.step("restart: exactly this command succeeds; a new container runs the new value", async () => {
    const commandId = await powerCommand(owner.page, url, id, "restart");
    const done = await waitForCommand(owner.page, url, id, commandId, 180_000);
    expect(done.last_command?.action).toBe("restart");
    const server = await waitForCoreServer(
      owner.page,
      url,
      id,
      "restarted with the new value",
      (s) =>
        s.runtime_state === "running" &&
        s.config_pending_restart === false &&
        Date.parse(s.effective_startup?.observed_at ?? "") > before.observedAt &&
        argvOf(s).includes(`motd=${RESTART_MOTD}`),
      120_000,
    );
    expect(server.generation, "the restart applied the changed generation").toBe(
      changed.generation,
    );
    expect(argvOf(server)).not.toContain("motd=second");
    expect(argvOf(server)).toContain("hidden=[redacted]");
    const after = await serverContainers(id);
    expect(after, "one container after the restart").toHaveLength(1);
    expect(after, "the restart created a new container").not.toEqual(before.containers);
  });
});

// AC: SPEC-0005 AC-38
test("AC-38: the admin deletes: gone for both users, no container, no data directory", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(10 * 60_000);
  const url = state.panelURL;
  const { admin, owner, sub } = await sessions(openSession, state, "delete");
  const id = await lifecycleId(owner, url);
  await test.step("the admin deletes: gone for both users, no container, no data directory", async () => {
    expect(await existsOnNode(state, serverDataDir(state, id)), "the data directory before").toBe(
      true,
    );
    await ok(admin.page, url, "DELETE", `/api/application/servers/${id}`, 202);
    // D32: gone from the client API at once.
    expect((await refused(owner.page, url, "GET", `/api/client/servers/${id}`)).status).toBe(404);
    expect((await listServers(owner.page, url)).map((s) => s.id)).not.toContain(id);
    expect((await listServers(sub.page, url)).map((s) => s.id)).not.toContain(id);
    // The row goes once the daemon's DeleteServer succeeded.
    await expect
      .poll(async () => (await admin.page.request.get(`/api/application/servers/${id}`)).status(), {
        message: "the admin view of the deleted server",
        timeout: 180_000,
        intervals: [500, 1000, 2000],
      })
      .toBe(404);
    expect(await serverContainers(id), "containers of the deleted server").toEqual([]);
    expect(await existsOnNode(state, serverDataDir(state, id)), "the data directory after").toBe(
      false,
    );
  });
});
