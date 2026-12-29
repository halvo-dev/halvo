// SPEC-0007 AC-17 (TASK-0066): a database on a MariaDB host on the node with
// container_access; the test server connects to it from inside its
// container; rotation invalidates the old password. With the decisions the
// flow rests on: S-15 (the container reaches the host only through the
// declared exception, D21/D41; protected tuples refused, D56), D67 (a revoked
// entry is out of force within 60 s while the node is connected) and D72
// (after a daemon restart the grant is back once Hello applied the settings).
//
// The MariaDB host is the pinned 10.11 image of SPEC-0007 D57 on the node's
// host network (harness/scheddb.ts), at the node's primary address: the
// panel reaches it there, and so do the containers, whose traffic to a local
// address of the node takes the INPUT path where S-15 drops everything but
// the container_access rule. Two probes run from inside the server container:
// the test server's own `dial` (console) and a MariaDB client in the server
// container's network namespace (password on stdin only).

import { randomBytes } from "node:crypto";
import type { components } from "../../../web/api-client/src/schema.ts";
import { startDaemon, stopDaemon } from "../harness/daemon.ts";
import { createServer, waitForInstallDone, waitForRuntime } from "../harness/eggs.ts";
import { expect, login, type Session, test } from "../harness/fixtures.ts";
import { call, clientServer, ok, powerAction, userId } from "../harness/network.ts";
import { eggIdByName } from "../harness/resources.ts";
import { readState, registerSecret, secretValue, updateState } from "../harness/run-state.ts";
import {
  ACCESS_DENIED,
  CANNOT_CONNECT,
  clientError,
  dialFromServer,
  HALVO_NETWORK,
  type Login,
  MARIADB_VERSION,
  mariadbClient,
  nodeAddress,
  pullMariaDB,
  removeMariaDB,
  runningServerContainer,
  startMariaDB,
  startPanel,
  stopPanel,
} from "../harness/scheddb.ts";

type DatabaseHost = components["schemas"]["DatabaseHost"];
type Database = components["schemas"]["Database"];
type DatabaseOperation = components["schemas"]["DatabaseOperation"];

const NATIVE_EGG_NAME = "Halvo test server";
const SERVER_NAME = "e2e-db";
const LIMITS = { memory_mib: 256, cpu_percent: 100, disk_mib: 1024 };
/** D67: a change of the node settings is in force within 60 s while the node is connected. */
const PUSH_BOUND_MS = 60_000;
const PROTECTED = "container_access_protected";

const shared: {
  serverId?: string;
  hostId?: string;
  port?: number;
  address?: string;
  database?: Database;
  password?: string;
} = {};

function need<K extends keyof typeof shared>(key: K): NonNullable<(typeof shared)[K]> {
  const value = shared[key];
  if (value === undefined) {
    throw new Error(`${key} is missing: an earlier step of the database flow failed`);
  }
  return value as NonNullable<(typeof shared)[K]>;
}

function nodeId(): string {
  const id = readState().nodeId;
  if (id === undefined) throw new Error("M1 did not enroll the node");
  return id;
}

const hostsPath = (id?: string) =>
  `/api/application/database-hosts${id === undefined ? "" : `/${id}`}`;
const dbPath = (server: string, ...rest: string[]) =>
  [`/api/client/servers/${server}/databases`, ...rest].join("/");

/** Polls `dial` from inside the server container until it reports `want`. */
async function expectDial(
  owner: Session,
  server: string,
  address: string,
  want: boolean,
  what: string,
  timeoutMs = PUSH_BOUND_MS,
): Promise<number> {
  const started = Date.now();
  await expect
    // A probe that cannot run (e.g. the console socket while halvod
    // restarts) answers nothing and is polled again; only a real answer counts.
    .poll(() => dialFromServer(owner.page, server, address).catch(() => null), {
      message: `${what}: dial ${address} from the container is ${want ? "ok" : "refused"}`,
      timeout: timeoutMs,
      intervals: [500, 1000, 2000],
    })
    .toBe(want);
  return Date.now() - started;
}

/** One statement with the MariaDB client from inside the server container. */
async function inContainer(server: string, login: Login, sql: string) {
  return mariadbClient({ container: await runningServerContainer(server) }, login, sql);
}

async function waitForOperation(
  owner: Session,
  url: string,
  server: string,
  database: string,
  operation: string,
): Promise<DatabaseOperation> {
  let op: DatabaseOperation | undefined;
  await expect
    .poll(
      async () => {
        op = await ok<DatabaseOperation>(
          owner.page,
          url,
          "GET",
          dbPath(server, database, "operations", operation),
          200,
        );
        return op.state === "succeeded" || op.state === "failed" || op.state === "canceled";
      },
      { message: `database operation ${operation} ends`, timeout: 120_000, intervals: [500, 1000] },
    )
    .toBe(true);
  return op as DatabaseOperation;
}

async function viewPassword(owner: Session, url: string, server: string, database: string) {
  const { password } = await ok<components["schemas"]["DatabasePassword"]>(
    owner.page,
    url,
    "GET",
    dbPath(server, database, "password"),
    200,
  );
  // S-13: the response sits in this session's HAR; the reporter redacts it.
  registerSecret("database-password", password);
  return password;
}

test.describe.configure({ mode: "serial" });

test.afterAll(async () => {
  await removeMariaDB(readState());
});

// AC: SPEC-0007 AC-17
test("AC-17 setup: MariaDB on the node, a running server, no access without the exception", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(15 * 60_000);
  const url = state.panelURL;
  const admin = await openSession("db-setup-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const owner = await openSession("db-setup-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");

  await test.step("the pinned MariaDB 10.11 image on the node's host network", async () => {
    await pullMariaDB();
    const root = randomBytes(24).toString("hex");
    registerSecret("database-root-password", root);
    shared.port = await startMariaDB(state, root);
    shared.address = await nodeAddress(state);
  });
  const port = need("port");
  const address = need("address");

  await test.step("a running server of the owner with one database slot", async () => {
    const body = {
      name: SERVER_NAME,
      node_id: nodeId(),
      egg_id: await eggIdByName(admin.page, NATIVE_EGG_NAME),
      owner_id: await userId(admin.page, url, state.owner.email),
      limits: LIMITS,
      database_limit: 1,
    };
    const { id } = await createServer(admin, url, body);
    const installed = await waitForInstallDone(admin.page, id, 120_000);
    expect(installed.server.provisioning).toBe("ready");
    expect(await powerAction(owner.page, url, id, "start")).toMatchObject({ status: 202 });
    await waitForRuntime(owner.page, id, "running", 120_000);
    shared.serverId = id;
  });
  const server = need("serverId");

  await test.step("S-15: without container_access the container cannot reach the node's port", async () => {
    // MariaDB listens on every node address; only the INPUT drop stands
    // between the container and the node address (one probe suffices:
    // nothing grants it yet, so a refusal cannot be a timing artifact).
    expect(await dialFromServer(owner.page, server, `${address}:${port}`)).toBe(false);
  });
});

// AC: SPEC-0007 AC-17
test("AC-17: the database host with container_access; protected tuples refused (D56)", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(5 * 60_000);
  const url = state.panelURL;
  const port = need("port");
  const address = need("address");
  const node = nodeId();
  const admin = await openSession("db-host-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const host = (access: Array<{ address: string; port: number }>) => ({
    name: "E2E MariaDB on the node",
    // D21/D41: the panel requires each container_access entry to be the
    // host's own address and port, so the panel and the containers use the
    // same node address (display_address defaults to it).
    host: address,
    port,
    admin_user: "root",
    admin_password: secretValue("database-root-password"),
    // D47: encrypted, unverified (the run's self-signed certificate).
    tls_mode: "required" as const,
    allow_private_network: true,
    node_ids: [node],
    container_access: access.map((a) => ({ node_id: node, ...a })),
  });

  await test.step("PostgreSQL's port and the Docker API are refused at the node address (panel validation, D56)", async () => {
    // D56: PostgreSQL listens on `*` in its container (port 5432), so the
    // panel's discovered tuples protect 5432 on every address; 2375 is the
    // Docker API rule. The detail pins the reason: the same code also means
    // "no protected tuples could be established" (fail closed), which must
    // not pass here. Only the panel half: the daemon's refusal and
    // "PostgreSQL unreachable from a container" are AC-25 (TASK-0064).
    for (const [protectedPort, detail] of [
      [5432, "The container access entry targets a protected service."],
      [2375, "The Docker API is protected."],
    ] as const) {
      const res = await admin.page.request.post(hostsPath(), {
        headers: { Origin: url },
        data: host([{ address, port: protectedPort }]),
      });
      const body = (await res.json().catch(() => ({}))) as { code?: string; detail?: string };
      expect(
        { status: res.status(), code: body.code, detail: body.detail },
        `container_access to ${address}:${protectedPort}`,
      ).toEqual({ status: 422, code: PROTECTED, detail });
    }
  });

  await test.step("the host saves with its connection test and one container_access entry", async () => {
    const saved = await ok<DatabaseHost>(
      admin.page,
      url,
      "POST",
      hostsPath(),
      201,
      host([{ address, port }]),
    );
    expect(saved).toMatchObject({
      engine: "mariadb",
      display_address: address,
      has_password: true,
      node_ids: [node],
      container_access: [{ node_id: node, address, port }],
    });
    expect(saved.version.startsWith(MARIADB_VERSION), saved.version).toBe(true);
    expect(JSON.stringify(saved)).not.toContain(secretValue("database-root-password"));
    shared.hostId = saved.id;
  });
});

// AC: SPEC-0007 AC-17
test("AC-17: the server connects from inside its container; rotation invalidates the old password", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(8 * 60_000);
  const url = state.panelURL;
  const server = need("serverId");
  const port = need("port");
  const address = need("address");
  const owner = await openSession("db-flow-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");

  await test.step("D67: the pushed exception opens the node address within 60 s", async () => {
    const took = await expectDial(owner, server, `${address}:${port}`, true, "after the host save");
    test.info().annotations.push({ type: "d67-grant-ms", description: String(took) });
  });

  await test.step("the owner creates a database; it becomes ready", async () => {
    const created = await ok<Database>(owner.page, url, "POST", dbPath(server), 202, {
      name: "e2e",
    });
    expect(created.state).toBe("creating");
    let current: Database | undefined;
    await expect
      .poll(
        async () => {
          current = (
            await ok<{ data: Database[] }>(owner.page, url, "GET", dbPath(server), 200)
          ).data.find((d) => d.id === created.id);
          return current?.state;
        },
        { message: "database ready", timeout: 120_000, intervals: [500, 1000] },
      )
      .toBe("ready");
    const db = current as Database;
    // The connection details point at the node address containers use.
    expect(db).toMatchObject({ host_id: need("hostId"), host_address: address, port, remote: "%" });
    expect(db.schema).toMatch(/^s[0-9a-z]{8}_e2e$/);
    expect(db.username).toMatch(/^u[0-9a-z]{8}_[0-9a-z]{10}$/);
    shared.database = db;
  });
  const db = need("database");

  await test.step("from inside the container: the user logs in and sees only its schema", async () => {
    const password = await viewPassword(owner, url, server, db.id);
    shared.password = password;
    const login: Login = { host: address, port, user: db.username, password, schema: db.schema };
    const who = await inContainer(server, login, "SELECT CURRENT_USER()");
    expect(who.exitCode, "login with the shown password").toBe(0);
    expect(who.stdout.trim()).toBe(`${db.username}@%`);
    const schemas = await inContainer(server, login, "SHOW DATABASES");
    expect(schemas.exitCode).toBe(0);
    expect(
      schemas.stdout.split("\n").filter((l) => l !== "" && l !== "information_schema"),
      "D17: grants only on the server's own schema",
    ).toEqual([db.schema]);
    expect((await inContainer(server, login, "CREATE TABLE t (id INT PRIMARY KEY)")).exitCode).toBe(
      0,
    );
  });

  await test.step("rotation: the old password stops working, the new one works", async () => {
    const old = need("password");
    const op = await ok<DatabaseOperation>(
      owner.page,
      url,
      "POST",
      dbPath(server, db.id, "password"),
      202,
    );
    expect(op.kind).toBe("rotate");
    expect(JSON.stringify(op), "D40: the rotate answer carries no password").not.toContain(old);
    expect((await waitForOperation(owner, url, server, db.id, op.id)).state).toBe("succeeded");
    const fresh = await viewPassword(owner, url, server, db.id);
    expect(fresh).not.toBe(old);
    const base = { host: address, port, user: db.username, schema: db.schema };
    const before = await inContainer(server, { ...base, password: old }, "SELECT 1");
    // Access denied, not a network failure: the connection reached MariaDB.
    expect(
      { exit: before.exitCode, error: clientError(before.stderr) },
      "the old password is refused after the rotation",
    ).toEqual({ exit: 1, error: ACCESS_DENIED });
    const after = await inContainer(server, { ...base, password: fresh }, "SELECT COUNT(*) FROM t");
    expect(after.exitCode, "the new password logs in").toBe(0);
    expect(after.stdout.trim()).toBe("0");
    shared.password = fresh;
  });
});

// AC: SPEC-0007 AC-17
test("D67: revoking container_access closes the address within 60 s; restoring reopens it", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(6 * 60_000);
  const url = state.panelURL;
  const server = need("serverId");
  const host = need("hostId");
  const port = need("port");
  const address = need("address");
  const admin = await openSession("db-revoke-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const owner = await openSession("db-revoke-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");

  const revoked = await ok<DatabaseHost>(admin.page, url, "PATCH", hostsPath(host), 200, {
    container_access: [],
  });
  expect(revoked.container_access).toEqual([]);
  const closed = await expectDial(
    owner,
    server,
    `${address}:${port}`,
    false,
    "after the revocation",
  );
  test.info().annotations.push({ type: "d67-revoke-ms", description: String(closed) });
  const db = need("database");
  const account: Login = {
    host: address,
    port,
    user: db.username,
    password: need("password"),
    schema: db.schema,
  };
  // Controls (review F3): from the halvo bridge, the path a server container
  // takes (S-15/D41 rules match iifname halvo0), the login now fails with a
  // connect error; from the node's host network the same account still logs
  // in, so the refusal is the firewall, not MariaDB being down.
  const bridge = await mariadbClient({ network: HALVO_NETWORK }, account, "SELECT 1");
  expect(
    { exit: bridge.exitCode, connect: CANNOT_CONNECT.includes(clientError(bridge.stderr) ?? 0) },
    "the bridge cannot connect while revoked",
  ).toEqual({ exit: 1, connect: true });
  const node = await mariadbClient({ network: "host" }, account, "SELECT 1");
  expect(node.exitCode, "MariaDB is up and the account valid from the node").toBe(0);
  // The database itself is untouched: the panel still reaches it.
  expect(
    (await ok<{ data: Database[] }>(owner.page, url, "GET", dbPath(server), 200)).data.find(
      (d) => d.id === db.id,
    )?.state,
  ).toBe("ready");

  const restored = await ok<DatabaseHost>(admin.page, url, "PATCH", hostsPath(host), 200, {
    container_access: [{ node_id: nodeId(), address, port }],
  });
  expect(restored.container_access).toHaveLength(1);
  await expectDial(owner, server, `${address}:${port}`, true, "after the restore");
  expect((await mariadbClient({ network: HALVO_NETWORK }, account, "SELECT 1")).exitCode).toBe(0);
});

/** The run's database account, read from the earlier steps. */
function account(): Login {
  const db = need("database");
  return {
    host: need("address"),
    port: need("port"),
    user: db.username,
    password: need("password"),
    schema: db.schema,
  };
}

/**
 * From the halvo bridge, like a server container: S-15 and the D41 rule
 * match iifname halvo0 only, so this takes the same nft path, but does not
 * depend on a server process surviving the daemon restart. (A halvod
 * restart in the macOS container node mode stops every server: the
 * legacy-volume false positive reported in TASK-0066's Results, being fixed
 * by the coordinator's fixlegacy ticket; use a server container again once
 * it is fixed.)
 */
const fromBridge = () =>
  mariadbClient({ network: HALVO_NETWORK }, account(), "SELECT CURRENT_USER()");

/** Stops halvod and starts it again; resolves with the restart time and its exit. */
async function restartDaemon(): Promise<{ at: number; exited: Promise<number | string> }> {
  await stopDaemon(readState());
  const at = Date.now();
  const daemon = startDaemon(readState());
  const pid = daemon.child.pid;
  if (pid === undefined) throw new Error("halvod run did not start");
  updateState((s) => {
    s.daemonPid = pid;
  });
  return { at, exited: daemon.exited };
}

/** Polls until the node is online with a link seen after `since`. */
async function linkedSince(admin: Session, url: string, since: number): Promise<void> {
  await expect
    .poll(
      async () => {
        const node = await ok<{ status: string; last_seen_at: string | null }>(
          admin.page,
          url,
          "GET",
          `/api/application/nodes/${nodeId()}`,
          200,
        );
        return node.status === "online" && Date.parse(node.last_seen_at ?? "") >= since;
      },
      { message: "node online with a link after the restart", timeout: 120_000 },
    )
    .toBe(true);
}

// AC: SPEC-0007 AC-17
test("daemon restart with the panel up: the container_access grant is in force again", async ({
  run: state,
  openSession,
}) => {
  // What this proves: after a halvod restart the grant is in force again
  // (probed from the halvo bridge). It does not observe the fail-closed
  // window, because Hello happens before the probe; the fail-closed test
  // below does, and the nft-level drop until Hello is AC-14 (TASK-0064).
  test.setTimeout(6 * 60_000);
  const admin = await openSession("db-restart-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const before = await fromBridge();
  expect(before.exitCode, "the grant holds from the bridge before the restart").toBe(0);
  expect(before.stdout.trim()).toBe(`${account().user}@%`);

  const { at } = await restartDaemon();
  await linkedSince(admin, state.panelURL, at);
  const started = Date.now();
  await expect
    .poll(async () => (await fromBridge()).exitCode, {
      message: "the database login from the bridge works again",
      timeout: 120_000,
      intervals: [1000, 2000],
    })
    .toBe(0);
  test.info().annotations.push({
    type: "restart-regrant-ms",
    description: String(Date.now() - started),
  });
});

// AC: SPEC-0007 AC-17
test("D72 fail closed: a daemon restarted without the panel holds no grant until the link is back", async ({
  run: state,
  openSession,
}) => {
  // What this proves, from the halvo bridge (the S-15/D41 path of a server
  // container): with the panel unreachable, a restarted halvod does not
  // carry its pre-restart container_access grant (connect error), while the
  // same account logs in from the node's host network (MariaDB is up); once
  // the panel is back and the node's link is up, the grant is in force again.
  // It does not tell whether the re-grant came from the Hello snapshot or
  // from the panel's start-up push of D71, and it does not read the nft
  // table (AC-14, TASK-0064).
  test.setTimeout(8 * 60_000);
  const admin = await openSession("db-fail-closed-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  expect((await fromBridge()).exitCode, "the grant holds before").toBe(0);

  await stopPanel();
  const { exited } = await restartDaemon();
  let daemonExit: number | string | undefined;
  void exited.then((code) => {
    daemonExit = code;
  });
  const cutOff = async () => {
    if (daemonExit !== undefined) {
      throw new Error(`halvod exited (${daemonExit}) without the panel; see logs/halvod-run.log`);
    }
    const r = await fromBridge();
    return r.exitCode === 1 && CANNOT_CONNECT.includes(clientError(r.stderr) ?? 0);
  };
  // No panel, so no Hello and no push: nothing can re-grant during the wait. A
  // client that connected just before the cut gets no answer: the next one tells.
  await expect
    .poll(cutOff, {
      message: "the restarted daemon without a panel cuts the bridge off from the host",
      timeout: 120_000,
      intervals: [1000, 2000],
    })
    .toBe(true);
  expect(
    (await mariadbClient({ network: "host" }, account(), "SELECT 1")).exitCode,
    "MariaDB is up and the account valid from the node",
  ).toBe(0);
  expect(await cutOff(), "still cut off while the panel is down").toBe(true);

  const panelBack = Date.now();
  await startPanel();
  await linkedSince(admin, state.panelURL, panelBack);
  const started = Date.now();
  await expect
    .poll(async () => (await fromBridge()).exitCode, {
      message: "the login from the bridge works again once the link is back",
      timeout: 120_000,
      intervals: [1000, 2000],
    })
    .toBe(0);
  test.info().annotations.push({
    type: "d72-regrant-ms",
    description: String(Date.now() - started),
  });
});

// AC: SPEC-0007 AC-17
test("AC-17 cleanup: deleting the database drops the account; the host deletes when empty", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(5 * 60_000);
  const url = state.panelURL;
  const server = need("serverId");
  const host = need("hostId");
  const db = need("database");
  const admin = await openSession("db-cleanup-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const owner = await openSession("db-cleanup-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");

  const inUse = await call(admin.page, url, "DELETE", hostsPath(host));
  expect(inUse.problem, "D15: a host with databases cannot be deleted").toMatchObject({
    status: 409,
    code: "database_host_in_use",
  });
  const op = await ok<DatabaseOperation>(owner.page, url, "DELETE", dbPath(server, db.id), 202);
  expect(op.kind).toBe("delete");
  await expect
    .poll(
      async () =>
        (await ok<{ data: Database[] }>(owner.page, url, "GET", dbPath(server), 200)).data.some(
          (d) => d.id === db.id,
        ),
      { message: "the database row is gone", timeout: 120_000, intervals: [500, 1000] },
    )
    .toBe(false);
  // From the bridge (see fromBridge): the grant is in force, so a refusal
  // can only be the server's access denial.
  const gone = await mariadbClient({ network: HALVO_NETWORK }, account(), "SELECT 1");
  expect(
    { exit: gone.exitCode, error: clientError(gone.stderr) },
    "the dropped account no longer logs in",
  ).toEqual({ exit: 1, error: ACCESS_DENIED });
  const deleted = await call(admin.page, url, "DELETE", hostsPath(host));
  expect(deleted.status, "delete the empty host").toBe(204);
  // Conditional because a halvod restart in the macOS container node mode
  // stops every server (legacy-volume false positive, fixlegacy ticket; see
  // TASK-0066 Results). Make it unconditional once that is fixed.
  if ((await clientServer(owner.page, url, server)).runtime_state === "running") {
    expect(await powerAction(owner.page, url, server, "stop")).toMatchObject({ status: 202 });
    await waitForRuntime(owner.page, server, "offline", 120_000);
  }
});
