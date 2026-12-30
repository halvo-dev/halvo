// TASK-0609 (TASK-0533): the REST operations bots and billing modules use,
// on the shipped panel, the root daemon and a real container.
//
// - A console line sent with an account API key is written to the process
//   (its echo is in the daemon's log), once per Idempotency-Key; a key
//   without the scope and a stopped server are refused.
// - The latest resources carry a sample of this run, 404 before the first.
// - start_on_completion starts a server after a good install and never after
//   a failed one.
// - One subuser reads like its list entry; the description has its own
//   permission, apart from the name.

import { bearer, createAccountKey, sudoPassword } from "../harness/auth.ts";
import { adminServer, waitForInstallDone, waitForRuntime } from "../harness/eggs.ts";
import { expect, test } from "../harness/fixtures.ts";
import { clientServer, ok, powerCommand } from "../harness/network.ts";
import {
  adminSession,
  answer,
  cleanUp,
  consoleLines,
  createOwned,
  importTestEgg,
  inviteSubuser,
  nonce,
  ownerSession,
  readyServer,
  type Schemas,
  startServer,
  subuserSession,
  url,
} from "../tools/parity-v1/stack.ts";

const servers: string[] = [];
const eggs: string[] = [];
let serverId = "";

test.beforeAll(async ({ openSession }) => {
  test.setTimeout(4 * 60_000);
  const admin = await adminSession(openSession, "owner-api-setup");
  serverId = await readyServer(admin, "owner-api");
  servers.push(serverId);
});

test.afterAll(async ({ openSession }) => {
  test.setTimeout(6 * 60_000);
  const admin = await adminSession(openSession, "owner-api-cleanup");
  await cleanUp(admin, { servers, eggs });
});

/** POST /command with an API key, from the runner's process like a bot. */
async function sendCommand(
  key: string,
  line: string,
  idempotencyKey: string,
): Promise<{ status: number; code?: string }> {
  const res = await fetch(new URL(`/api/client/servers/${serverId}/command`, url()), {
    method: "POST",
    headers: {
      Authorization: `Bearer ${key}`,
      "Content-Type": "application/json",
      "Idempotency-Key": idempotencyKey,
    },
    body: JSON.stringify({ line }),
    signal: AbortSignal.timeout(60_000),
  });
  const body = (await res.json().catch(() => ({}))) as { code?: string };
  return { status: res.status, code: body.code };
}

test("a command over REST with an API key reaches the process once; a stopped server refuses it", async ({
  openSession,
}) => {
  const owner = await ownerSession(openSession, "owner-api-command");
  await sudoPassword(owner, "owner-password");
  // Without server.details.read a key sees no server at all (404).
  const key = await createAccountKey(owner, {
    description: "E2E command",
    scopes: ["server.details.read", "server.console.command"],
  });
  const reader = await createAccountKey(owner, {
    description: "E2E read only",
    scopes: ["server.details.read", "server.console.read"],
  });
  await startServer(owner, serverId);

  const line = `rest-${nonce()}`;
  const once = `e2e-${nonce()}${nonce()}`;
  expect(await sendCommand(key.key, line, once)).toEqual({
    status: 204,
    code: undefined,
  });
  await expect
    .poll(() => consoleLines(owner, serverId), {
      message: "the process echoes the line",
    })
    .toContain(`echo: ${line}`);

  // The retry answers like the first call; the marker after it proves that
  // the process would have echoed a second write by now.
  expect(await sendCommand(key.key, line, once)).toEqual({
    status: 204,
    code: undefined,
  });
  const marker = `after-${nonce()}`;
  expect((await sendCommand(key.key, marker, `e2e-${nonce()}${nonce()}`)).status).toBe(204);
  await expect
    .poll(() => consoleLines(owner, serverId), {
      message: "the process echoes the marker",
    })
    .toContain(`echo: ${marker}`);
  const echoes = (await consoleLines(owner, serverId)).filter((l) => l === `echo: ${line}`);
  expect(echoes, "one write per Idempotency-Key").toHaveLength(1);

  expect(await sendCommand(reader.key, line, `e2e-${nonce()}${nonce()}`)).toEqual({
    status: 403,
    code: "forbidden",
  });

  await powerCommand(owner.page, url(), serverId, "stop");
  await waitForRuntime(owner.page, serverId, "offline", 60_000);
  expect(await sendCommand(key.key, line, `e2e-${nonce()}${nonce()}`)).toEqual({
    status: 409,
    code: "server_not_running",
  });
  for (const id of [key.id, reader.id]) {
    await ok(owner.page, url(), "DELETE", `/api/client/account/api-keys/${id}`, 204);
  }
  expect((await bearer(key.key, "GET", "/api/client/servers")).status, "deleted key").toBe(401);
});

test("the latest resources are a sample of the running container", async ({ openSession }) => {
  test.setTimeout(4 * 60_000);
  const admin = await adminSession(openSession, "owner-api-resources-admin");
  const id = await readyServer(admin, "owner-api-resources");
  servers.push(id);
  const owner = await ownerSession(openSession, "owner-api-resources");
  const path = `/api/client/servers/${id}/resources`;
  expect(await answer(owner, "GET", path), "no sample before the first start").toEqual({
    status: 404,
    code: "not_found",
  });
  const before = Date.now();
  await startServer(owner, id);
  await expect
    .poll(async () => (await answer(owner, "GET", path)).status, {
      message: "the node reported a sample",
      timeout: 120_000,
      intervals: [1000, 2000],
    })
    .toBe(200);
  const sample = await ok<Schemas["ServerResources"]>(owner.page, url(), "GET", path, 200);
  expect(Date.parse(sample.sampled_at), "sampled after this start").toBeGreaterThanOrEqual(before);
  expect(Date.parse(sample.sampled_at)).toBeLessThanOrEqual(Date.now() + 1000);
  expect(sample.memory_bytes, "the container uses memory").toBeGreaterThan(0);
  expect(sample.memory_limit_bytes).toBeGreaterThanOrEqual(sample.memory_bytes);
  expect(sample.disk_quota_bytes).toBe(1024 * 1024 * 1024);
});

test("start_on_completion starts after a good install and not after a failed one", async ({
  openSession,
}) => {
  test.setTimeout(6 * 60_000);
  const admin = await adminSession(openSession, "owner-api-autostart");
  const install = (script: string) => ({
    install: {
      image: "halvo/test-installer:m2",
      shell: "ash",
      script,
      timeout_seconds: 120,
    },
  });
  const good = await importTestEgg(admin, "Owner parity good install", install("echo installed\n"));
  const bad = await importTestEgg(admin, "Owner parity failed install", install("exit 3\n"));
  eggs.push(good.id, bad.id);

  const failing = await createOwned(admin, "owner-api-failed", {
    egg_id: bad.id,
    start_on_completion: true,
  });
  servers.push(failing);
  const failed = await waitForInstallDone(admin.page, failing, 120_000);
  expect(failed.install).toMatchObject({ state: "failed", exit_code: 3 });

  // Created after the failure: once this one runs, a start of the failed
  // server would have been sent too.
  const starting = await createOwned(admin, "owner-api-good", {
    egg_id: good.id,
    start_on_completion: true,
  });
  servers.push(starting);
  await waitForRuntime(admin.page, starting, "running", 180_000);
  expect((await adminServer(admin.page, starting)).install.state).toBe("succeeded");
  expect((await clientServer(admin.page, url(), starting)).last_command).toMatchObject({
    action: "start",
    status: "succeeded",
  });

  const left = await clientServer(admin.page, url(), failing);
  expect(left.runtime_state, "a failed install starts nothing").toBe("offline");
  expect(left.last_command?.action).not.toBe("start");
});

test("one subuser reads like its list entry; the description has its own permission", async ({
  openSession,
}) => {
  const base = `/api/client/servers/${serverId}`;
  const owner = await ownerSession(openSession, "owner-api-subusers");
  const member = await inviteSubuser(owner, serverId, ["server.settings.description"]);
  const list = await ok<{ data: Schemas["Subuser"][] }>(
    owner.page,
    url(),
    "GET",
    `${base}/subusers`,
    200,
  );
  const single = await ok<Schemas["Subuser"]>(
    owner.page,
    url(),
    "GET",
    `${base}/subusers/${member.id}`,
    200,
  );
  expect(single).toEqual(list.data.find((s) => s.id === member.id));

  const subuser = await subuserSession(openSession, "owner-api-subuser");
  expect(await answer(subuser, "GET", `${base}/subusers/${member.id}`)).toEqual({
    status: 403,
    code: "forbidden",
  });
  const description = `Described by a subuser ${nonce()}`;
  const before = await clientServer(owner.page, url(), serverId);
  await ok(subuser.page, url(), "PATCH", `${base}/settings/description`, 200, {
    description,
  });
  expect((await clientServer(owner.page, url(), serverId)).description).toBe(description);
  expect(await answer(subuser, "PATCH", `${base}/settings`, { name: "renamed" })).toEqual({
    status: 403,
    code: "forbidden",
  });

  await ok(owner.page, url(), "PATCH", `${base}/subusers/${member.id}`, 200, {
    permissions: ["server.settings.rename"],
  });
  expect(
    await answer(subuser, "PATCH", `${base}/settings/description`, {
      description: "no",
    }),
    "renaming does not include the description operation",
  ).toEqual({ status: 403, code: "forbidden" });
  const name = `${before.name}-renamed`;
  await ok(subuser.page, url(), "PATCH", `${base}/settings`, 200, { name });
  expect(await clientServer(owner.page, url(), serverId)).toMatchObject({
    name,
    description,
  });
});
