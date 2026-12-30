// TASK-0610: nodes and allocations of an admin on the real daemon.
//
// What only the real stack shows: after the bulk change of an address the
// port of a server answers on the new address, the SFTP alias that the panel
// shows leads to the server, and `halvo server power --all` reaches every
// container of the node. Placement by capacity, the public flag, locked
// allocations and hidden ports need no daemon; Go tests cover them.

import { waitForRuntime } from "../harness/eggs.ts";
import { getSftpDetails, type SftpDetails, sftpTarget } from "../harness/files.ts";
import { expect, test } from "../harness/fixtures.ts";
import { expectBanner, listNodeAllocations, ok, probePort } from "../harness/network.ts";
import { consoleProbe } from "../harness/scheddb.ts";
import { sftpOK } from "../harness/sftp.ts";
import { runningContainers } from "../harness/v113.ts";
import { changeNode, halvo, nodePath } from "../tools/parity-v1/admin-node.ts";
import {
  adminSession,
  cleanUp,
  nodeId,
  ownerSession,
  readyServer,
  type Schemas,
  startServer,
  url,
} from "../tools/parity-v1/stack.ts";

/** Addresses and a port of this file only. */
const OLD_IP = "127.0.0.5";
const NEW_IP = "127.0.0.6";
const PORT = 25610;
const CONTAINER_PORT = 25565;
/** Another name of the address on which the run's SFTP listens. */
const ALIAS = "localhost";

const servers: string[] = [];

test.afterAll(async ({ openSession }) => {
  const admin = await adminSession(openSession, "admin-nodes-clean");
  await changeNode(admin, { sftp_alias: null });
  await cleanUp(admin, { servers });
  for (const ip of [OLD_IP, NEW_IP]) {
    for (const { id } of await listNodeAllocations(admin.page, url(), nodeId(), ip)) {
      await ok(admin.page, url(), "DELETE", `${nodePath()}/allocations/${id}`, 204);
    }
  }
});

test("a port answers on the address that a bulk change gave it", async ({
  run: state,
  openSession,
}) => {
  const admin = await adminSession(openSession, "admin-nodes-ip");
  await ok(admin.page, url(), "POST", `${nodePath()}/allocations`, 201, {
    ip: OLD_IP,
    ports: [`${PORT}-${PORT + 2}`],
    alias: null,
  });
  expect(
    await ok(admin.page, url(), "PATCH", `${nodePath()}/allocations/ip`, 200, {
      old_ip: OLD_IP,
      new_ip: NEW_IP,
    }),
  ).toEqual({ updated: 3 });
  const id = await readyServer(admin, "parity-nodes-ip", {
    allocations: {
      auto: { ip: NEW_IP, port_start: PORT, port_end: PORT, dedicated_ip: false, count: 1 },
    },
  } as Partial<Schemas["ServerCreateRequest"]>);
  servers.push(id);
  await startServer(admin, id);
  expect(await consoleProbe(admin.page, id, `listen ${CONTAINER_PORT}`, /^listen /)).toBe(
    `listen ok ${CONTAINER_PORT}`,
  );
  await expectBanner(state, NEW_IP, PORT, CONTAINER_PORT);
  expect(await probePort(state, "tcp", OLD_IP, PORT), "the old address").toBeNull();
});

test("the owner logs in to SFTP at the alias of the node", async ({ openSession }) => {
  const admin = await adminSession(openSession, "admin-nodes-alias");
  const owner = await ownerSession(openSession, "admin-nodes-alias-owner");
  const id = await readyServer(admin, "parity-nodes-alias");
  servers.push(id);
  const shown = async () => (await getSftpDetails(owner.page, id)).details as SftpDetails;
  const real = await shown();
  await changeNode(admin, { sftp_alias: ALIAS });
  const aliased = await shown();
  expect(aliased).toEqual({ ...real, host: ALIAS });
  await sftpOK(sftpTarget(aliased), "owner-password", "ls", ["."]);
});

test("halvo server power reaches every server of the node and names a refused one", async ({
  openSession,
}) => {
  const admin = await adminSession(openSession, "admin-nodes-power");
  const ids = [
    await readyServer(admin, "parity-nodes-power-a"),
    await readyServer(admin, "parity-nodes-power-b"),
  ];
  servers.push(...ids);
  const [a, b] = ids as [string, string];
  const power = (action: string, ...targets: string[]) =>
    halvo(["server", "power", "--node", nodeId(), "--action", action, ...targets]);

  // Named servers, because --all would also start what other specs left.
  const started = await power("start", a, b);
  expect(started.code, started.errors).toBe(0);
  for (const id of ids) await waitForRuntime(admin.page, id, "running", 120_000);

  const stopped = await power("stop", "--all");
  expect(stopped.code, stopped.errors).toBe(0);
  for (const id of ids) {
    expect(stopped.lines).toContainEqual(expect.stringMatching(new RegExp(`^${id}\tqueued\t`)));
    await waitForRuntime(admin.page, id, "offline", 60_000);
    expect(await runningContainers(id), "no container runs").toEqual([]);
  }

  await ok(admin.page, url(), "POST", `/api/application/servers/${b}/suspension`, 200, {
    suspended: true,
  });
  const partly = await power("start", a, b);
  expect(partly.code, "a refused server is an error for a script").toBe(1);
  expect(partly.lines).toEqual([
    expect.stringMatching(new RegExp(`^${a}\tqueued\t`)),
    expect.stringMatching(new RegExp(`^${b}\trefused\tserver_suspended`)),
  ]);
  await waitForRuntime(admin.page, a, "running", 120_000);
  expect(await runningContainers(b)).toEqual([]);
});
