// SPEC-0005 AC-37 (TASK-0046): the subuser flow end to end, real panel, root
// daemon, Docker and PostgreSQL.
//
// - The owner invites an existing account with console read, files read and
//   SFTP; the response carries an opaque membership ID, never a user ID (D52).
// - The subuser sees the server with `access: subuser` and its effective
//   permissions (D43), opens a console socket, lists the files, connects
//   with SFTP; settings and the subuser list are 403, not 404 (D21).
// - S-03: the owner removes `server.files.read` → the subuser's open SFTP
//   session and console socket end within 1 s of the change (a deadline
//   measured from the response, never a sleep); a reconnected console
//   works; a files token is 403.
// - The owner removes the subuser → 404 for the subuser, and its console
//   ends again within 1 s.
// - UI part (server list marker, console and file manager pages, hidden
//   settings tab, invite dialog through the page).

import {
  createServer,
  type ServerCreate,
  waitForInstallDone,
  waitForRuntime,
} from "../harness/eggs.ts";
import { SUBUSER_GRANT, SUBUSER_REDUCED } from "../harness/coreops.ts";
import {
  filesToken,
  fsFetch,
  getSftpDetails,
  q,
  requestFilesToken,
  type SftpDetails,
  sftpTarget,
} from "../harness/files.ts";
import { expect, login, type Session, test } from "../harness/fixtures.ts";
import {
  clientServer,
  consoleClosed,
  listServers,
  ok,
  openConsoleSocket,
  powerAction,
  refused,
  type Subuser,
  userId,
} from "../harness/network.ts";
import { eggIdByName } from "../harness/resources.ts";
import { readState } from "../harness/run-state.ts";
import { holdSession, parseEntries, sftpOK } from "../harness/sftp.ts";
import {
  ACCESS_LABELS,
  coreRoutes,
  coreUi,
  fileBrowser,
  grantPermission,
  routes,
} from "../harness/ui.ts";

test.describe.configure({ mode: "serial" });
// TASK-0264: the sweep after this project (harness/cleanup.ts) keeps the
// network flow's server (core-pages, core-network-restart) and this one,
// whose pages core-pages checks; core-pages deletes it.
test.use({ keepServers: ["e2e-core-network", "e2e-core-subusers"] });

const NATIVE_EGG_NAME = "Halvo test server";
const SERVER_NAME = "e2e-core-subusers";
const LIMITS = { memory_mib: 256, cpu_percent: 100, disk_mib: 1024 };
/** S-03 (AC-37): every session of the server ends within this time after the change. */
const REVOCATION_BOUND_MS = 1_000;
/** A guard against a hang only; the bound above is what is asserted. */
const HANG_GUARD_MS = 30_000;

const shared: { serverId?: string; subuserId?: string } = {};

function fromFlow<K extends keyof typeof shared>(key: K): NonNullable<(typeof shared)[K]> {
  const value = shared[key];
  if (value === undefined) {
    throw new Error(`${key} is missing: an earlier step of the subuser flow failed`);
  }
  return value as NonNullable<(typeof shared)[K]>;
}

function nodeId(): string {
  const id = readState().nodeId;
  if (id === undefined) {
    throw new Error("no node in the run state: the M1 flow did not enroll one");
  }
  return id;
}

function guarded<T>(p: Promise<T>, what: string): Promise<T> {
  return Promise.race([
    p,
    new Promise<T>((_, reject) => {
      setTimeout(
        () => reject(new Error(`${what} did not happen within ${HANG_GUARD_MS} ms`)),
        HANG_GUARD_MS,
      );
    }),
  ]);
}

async function patchPermissions(
  owner: Session,
  panelURL: string,
  id: string,
  sub: string,
  permissions: string[],
) {
  const res = await owner.page.request.patch(`/api/client/servers/${id}/subusers/${sub}`, {
    headers: { Origin: panelURL },
    data: { permissions },
  });
  const at = Date.now();
  expect(res.status(), "subuser update").toBe(200);
  return { at, subuser: (await res.json()) as Subuser };
}

// AC: SPEC-0005 AC-37
test("AC-37: invite, subuser access, S-03 within 1 s after a reduction, removal → 404", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(10 * 60_000);
  const url = state.panelURL;
  const admin = await openSession("core-subusers-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const owner = await openSession("core-subusers-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");
  const sub = await openSession("core-subusers-subuser", { access: "nonPrivileged" });
  await login(sub, state.subuser, "subuser-password");

  await test.step("a running server of the owner", async () => {
    const body: ServerCreate = {
      name: SERVER_NAME,
      node_id: nodeId(),
      egg_id: await eggIdByName(admin.page, NATIVE_EGG_NAME),
      owner_id: await userId(admin.page, url, state.owner.email),
      limits: LIMITS,
    };
    const { id } = await createServer(admin, url, body);
    shared.serverId = id;
    await waitForInstallDone(admin.page, id, 120_000);
    expect(await powerAction(owner.page, url, id, "start")).toMatchObject({ status: 202 });
    await waitForRuntime(owner.page, id, "running", 120_000);
  });
  const id = fromFlow("serverId");

  await test.step("the subuser has no access before the invitation (D21: 404)", async () => {
    expect((await refused(sub.page, url, "GET", `/api/client/servers/${id}`)).status).toBe(404);
  });

  await test.step("the owner invites the existing account with console, files read and SFTP", async () => {
    const created = await ok<Subuser & Record<string, unknown>>(
      owner.page,
      url,
      "POST",
      `/api/client/servers/${id}/subusers`,
      201,
      { email: state.subuser.email, permissions: SUBUSER_GRANT },
    );
    expect(created.id).toMatch(/^sub_[0-9a-z]{26}$/);
    expect(created.email).toBe(state.subuser.email);
    expect([...created.permissions].sort()).toEqual([...SUBUSER_GRANT].sort());
    // D52: the membership never exposes the global user ID.
    const subuserUserId = await userId(admin.page, url, state.subuser.email);
    expect(JSON.stringify(created)).not.toContain(subuserUserId);
    shared.subuserId = created.id;
    const list = await ok<{ data: Subuser[] }>(
      owner.page,
      url,
      "GET",
      `/api/client/servers/${id}/subusers`,
      200,
    );
    expect(list.data.map((s) => s.id)).toEqual([created.id]);
  });
  const subuserId = fromFlow("subuserId");

  await test.step("the subuser sees the server as subuser with its effective permissions", async () => {
    const listed = (await listServers(sub.page, url)).find((s) => s.id === id);
    expect(listed?.access).toBe("subuser");
    expect(listed?.subuser_id).toBe(subuserId);
    const server = await clientServer(sub.page, url, id);
    expect([...(server.effective_permissions ?? [])].sort()).toEqual(
      [...SUBUSER_GRANT, "server.details.read"].sort(),
    );
    // Settings are not granted: it holds server.details.read, so 403, not 404 (D21).
    expect(
      await refused(sub.page, url, "PATCH", `/api/client/servers/${id}/settings`, {
        name: "taken-over",
      }),
    ).toMatchObject({ status: 403, code: "forbidden" });
    expect(await refused(sub.page, url, "GET", `/api/client/servers/${id}/subusers`)).toMatchObject(
      {
        status: 403,
        code: "forbidden",
      },
    );
  });

  await test.step("the subuser opens the console and lists the files", async () => {
    const page = await sub.context.newPage();
    await page.goto(routes.servers);
    await openConsoleSocket(page, id, "first");
    await page.close();
    const token = await filesToken(sub.page, url, id, "read");
    expect((await fsFetch(token, `/entries?path=${q(".")}`)).status).toBe(200);
    // A read grant yields no write token.
    expect(await requestFilesToken(sub.page, url, id, "write")).toMatchObject({ status: 403 });
  });

  const details = await getSftpDetails(sub.page, id);
  expect(details.status, "SFTP details for the subuser").toBe(200);
  const target = sftpTarget(details.details as SftpDetails);
  expect(target.username).toBe(`${state.subuser.username}.${id}`);

  await test.step("the subuser connects with SFTP", async () => {
    const listed = parseEntries(await sftpOK(target, "subuser-password", "ls", ["."]));
    expect(Array.isArray(listed)).toBe(true);
  });

  // Held sessions of the subuser: SFTP and a console socket in its own page.
  const held = holdSession(target, "subuser-password");
  await held.ready;
  const consolePage = await sub.context.newPage();
  await consolePage.goto(routes.servers);
  await openConsoleSocket(consolePage, id, "before");

  let reducedAt = 0;
  await test.step("S-03: the owner removes files.read", async () => {
    const { at, subuser } = await patchPermissions(owner, url, id, subuserId, SUBUSER_REDUCED);
    reducedAt = at;
    expect([...subuser.permissions].sort()).toEqual([...SUBUSER_REDUCED].sort());
  });

  await test.step("the subuser's SFTP session ends within 1 s", async () => {
    const closedAt = await guarded(held.closed, "the SFTP close");
    expect(closedAt - reducedAt, "SFTP close after the reduction (ms)").toBeLessThanOrEqual(
      REVOCATION_BOUND_MS,
    );
  });

  await test.step("the subuser's console socket ends with session_revoked within 1 s", async () => {
    const closed = await guarded(consoleClosed(consolePage, "before"), "the console close");
    expect(closed.errorCode).toBe("session_revoked");
    expect(closed.code).toBe(4401);
    expect(closed.at - reducedAt, "console close after the reduction (ms)").toBeLessThanOrEqual(
      REVOCATION_BOUND_MS,
    );
  });

  await test.step("a reconnected console works; listing files is 403", async () => {
    await openConsoleSocket(consolePage, id, "after");
    expect(await requestFilesToken(sub.page, url, id, "read")).toMatchObject({
      status: 403,
      code: "forbidden",
    });
    const server = await clientServer(sub.page, url, id);
    expect(server.effective_permissions ?? []).not.toContain("server.files.read");
  });

  let removedAt = 0;
  await test.step("the owner removes the subuser: 404, and its console ends within 1 s", async () => {
    const res = await owner.page.request.delete(`/api/client/servers/${id}/subusers/${subuserId}`, {
      headers: { Origin: url },
    });
    removedAt = Date.now();
    expect(res.status(), "subuser removal").toBe(204);
    const closed = await guarded(consoleClosed(consolePage, "after"), "the console close");
    expect(closed.errorCode).toBe("session_revoked");
    expect(closed.at - removedAt, "console close after the removal (ms)").toBeLessThanOrEqual(
      REVOCATION_BOUND_MS,
    );
    expect((await refused(sub.page, url, "GET", `/api/client/servers/${id}`)).status).toBe(404);
    expect((await listServers(sub.page, url)).map((s) => s.id)).not.toContain(id);
  });

  await held.stop();
});

// AC: SPEC-0005 AC-37
test("AC-37 (UI): the subuser's list marks the server; settings are hidden and refused", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(5 * 60_000);
  const id = fromFlow("serverId");
  const url = state.panelURL;
  const owner = await openSession("core-subusers-ui-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");
  const sub = await openSession("core-subusers-ui-subuser", { access: "nonPrivileged" });
  await login(sub, state.subuser, "subuser-password");

  // The invitation through the subusers page (AC-34): dialog, email, matrix.
  const { page } = owner;
  await page.goto(coreRoutes.subusers(id));
  const ui = coreUi(page);
  await ui.invite.click();
  await expect(ui.inviteDialog).toBeVisible();
  await ui.inviteEmail.fill(state.subuser.email);
  for (const key of SUBUSER_GRANT) {
    await grantPermission(page, key);
  }
  const answered = page.waitForResponse(
    (r) => r.request().method() === "POST" && r.url().endsWith(`/servers/${id}/subusers`),
  );
  await ui.sendInvite.click();
  expect((await answered).status(), "invitation through the page").toBe(201);

  await sub.page.goto(routes.servers);
  // TASK-0432: the access shows as text in the row's meta line, not as a badge.
  const access = coreUi(sub.page).rowAccess(id, "subuser");
  await expect(access).toBeVisible({ timeout: 30_000 });
  await expect(access).toHaveText(ACCESS_LABELS.subuser);
  // The console and the file manager in the browser (the SPA before
  // TASK-0045 shows them to owners and root admins only).
  await sub.page.goto(routes.server(id));
  // Read-only console: connected, no command input (server.console.command not granted).
  await expect(coreUi(sub.page).consoleConnected).toBeVisible({ timeout: 30_000 });
  await expect(coreUi(sub.page).consoleReadOnly).toBeVisible();
  await expect(coreUi(sub.page).tab(/^files$/i)).toBeVisible();
  await expect(coreUi(sub.page).tab(/^settings$/i)).toHaveCount(0);
  await sub.page.goto(routes.files(id));
  await expect(fileBrowser(sub.page).table.or(fileBrowser(sub.page).empty)).toBeVisible({
    timeout: 30_000,
  });
  expect(
    await refused(sub.page, url, "PATCH", `/api/client/servers/${id}/settings`, {
      name: "taken-over",
    }),
  ).toMatchObject({ status: 403, code: "forbidden" });

  // Leave again, so later flows see the server without the subuser.
  const server = await clientServer(sub.page, url, id);
  expect(server.subuser_id).toMatch(/^sub_/);
  const res = await sub.page.request.delete(
    `/api/client/servers/${id}/subusers/${server.subuser_id}`,
    {
      headers: { Origin: url },
    },
  );
  expect(res.status(), "the subuser leaves (D16)").toBe(204);
});
