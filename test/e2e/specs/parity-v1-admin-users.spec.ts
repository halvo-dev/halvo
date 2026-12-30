// TASK-0610: what an admin does to a user's servers and keys, and what that
// ends on the node (S-03).
//
// What only the real stack shows: containers stop and open SFTP and console
// sessions end after an action in the panel. Who may act on whom, the other
// account actions and the reset mail need no daemon; Go tests cover them.

import { holdConsole } from "../harness/activity.ts";
import { bearer, createAccountKey, sudoPassword, within } from "../harness/auth.ts";
import { waitForRuntime } from "../harness/eggs.ts";
import { getSftpDetails, type SftpDetails, sftpTarget } from "../harness/files.ts";
import { expect, type Session, test } from "../harness/fixtures.ts";
import { ok, powerAction, userId } from "../harness/network.ts";
import { registerSecret } from "../harness/run-state.ts";
import { holdSession, sftp, sftpOK } from "../harness/sftp.ts";
import { generateEd25519 } from "../harness/sshkey.ts";
import { runningContainers } from "../harness/v113.ts";
import {
  adminSession,
  cleanUp,
  ownerSession,
  readyServer,
  type Schemas,
  startServer,
  url,
} from "../tools/parity-v1/stack.ts";

/** S-03: sessions on the node end within 5 s; the guard only ends a hang. */
const REVOCATION_BOUND_MS = 5_000;
const HANG_GUARD_MS = 30_000;

const servers: string[] = [];

async function userPath(admin: Session, email: string): Promise<string> {
  return `/api/application/users/${await userId(admin.page, url(), email)}`;
}

const target = async (owner: Session, id: string) =>
  sftpTarget((await getSftpDetails(owner.page, id)).details as SftpDetails);

test.afterAll(async ({ openSession }) => {
  await cleanUp(await adminSession(openSession, "admin-users-clean"), { servers });
});

test("suspending all servers of a user stops them and ends the open sessions", async ({
  run: state,
  openSession,
}) => {
  const admin = await adminSession(openSession, "admin-users-suspend");
  const owner = await ownerSession(openSession, "admin-users-suspend-owner");
  const ids = [
    await readyServer(admin, "parity-users-a"),
    await readyServer(admin, "parity-users-b"),
  ];
  servers.push(...ids);
  const [a, b] = ids as [string, string];
  for (const id of ids) await startServer(owner, id);
  const path = await userPath(admin, state.owner.email);
  const suspend = (suspended: boolean) =>
    ok(admin.page, url(), "PUT", `${path}/servers/suspension`, 204, { suspended });
  await sudoPassword(admin, "admin-password");

  const sftpTo = await target(owner, a);
  const files = holdSession(sftpTo, "owner-password");
  const consoleOf = await holdConsole(owner.page, url(), b);
  try {
    await files.ready;
    await within(consoleOf.ready, HANG_GUARD_MS, "the console's auth_ok");
    let early = false;
    for (const closed of [files.closed, consoleOf.closed]) {
      void closed.then(() => {
        early = true;
      });
    }
    // A round trip on each path: both sessions were open until now.
    await sftpOK(sftpTo, "owner-password", "ls", ["."]);
    expect(early, "both sessions are open before the suspension").toBe(false);

    await suspend(true);
    const at = Date.now();
    const filesClosed = await within(files.closed, HANG_GUARD_MS, "the end of the SFTP session");
    const consoleClosed = await within(consoleOf.closed, HANG_GUARD_MS, "the end of the console");
    expect(filesClosed - at).toBeLessThanOrEqual(REVOCATION_BOUND_MS);
    expect(consoleClosed.at - at).toBeLessThanOrEqual(REVOCATION_BOUND_MS);
  } finally {
    await files.stop();
    consoleOf.stop();
  }
  for (const id of ids) {
    await waitForRuntime(admin.page, id, "offline", 60_000);
    expect(await runningContainers(id), "no container runs").toEqual([]);
    expect(await powerAction(owner.page, url(), id, "start")).toMatchObject({
      code: "server_suspended",
    });
  }
  expect((await sftp(sftpTo, "owner-password", "ls", ["."])).outcome).not.toBe("ok");

  await suspend(false);
  await startServer(owner, a);
  expect(await runningContainers(b), "nothing starts by itself").toEqual([]);
  await sftpOK(sftpTo, "owner-password", "ls", ["."]);
});

test("an SSH key and an API key that an admin deletes end at once", async ({
  run: state,
  openSession,
}) => {
  const admin = await adminSession(openSession, "admin-users-keys");
  const owner = await ownerSession(openSession, "admin-users-keys-owner");
  const id = await readyServer(admin, "parity-users-keys");
  servers.push(id);
  const path = await userPath(admin, state.owner.email);
  await sudoPassword(admin, "admin-password");
  await sudoPassword(owner, "owner-password");

  const pair = generateEd25519("e2e-admin-parity");
  registerSecret("ssh-private-key-admin-parity", pair.privatePem);
  const credential = { key: "ssh-private-key-admin-parity" };
  await ok(owner.page, url(), "POST", "/api/client/account/ssh-keys", 201, {
    name: "Parity key",
    public_key: pair.publicLine,
  });
  const key = await createAccountKey(owner, { description: "Parity key" });
  const read = () => bearer(key.key, "GET", `/api/client/servers/${id}`);
  expect((await read()).status).toBe(200);
  const { data } = await ok<Schemas["SshKeyList"]>(
    admin.page,
    url(),
    "GET",
    `${path}/ssh-keys`,
    200,
  );
  const listed = data.find((k) => k.fingerprint === pair.fingerprint);
  expect(listed?.name, "the admin sees the key by its fingerprint").toBe("Parity key");

  const sftpTo = await target(owner, id);
  const held = holdSession(sftpTo, credential);
  try {
    await held.ready;
    await ok(admin.page, url(), "DELETE", `${path}/ssh-keys/${listed?.id}`, 204);
    const at = Date.now();
    const closed = await within(held.closed, HANG_GUARD_MS, "the end of the SFTP session");
    expect(closed - at).toBeLessThanOrEqual(REVOCATION_BOUND_MS);
  } finally {
    await held.stop();
  }
  expect((await sftp(sftpTo, credential, "ls", ["."])).outcome).toBe("auth_failed");
  await sftpOK(sftpTo, "owner-password", "ls", ["."]);

  expect((await read()).status, "the API key is another credential").toBe(200);
  await ok(admin.page, url(), "DELETE", `${path}/api-keys/${key.id}`, 204);
  expect((await read()).status).toBe(401);
});
