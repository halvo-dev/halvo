// SPEC-0005 AC-36 (TASK-0046): the network flow end to end, real panel, root
// daemon, Docker and PostgreSQL. Runs after the SPEC-0004 projects on the
// node of the M1 flow, with the native test-server egg.
//
// - The admin creates allocations on 127.0.0.2 (25565–25570); the node's
//   daemon API and SFTP ports are refused (T-C10, D3), `::1` too (D2).
// - A server of the owner is created with auto allocation (the lowest free
//   port becomes primary), started, and the test server's `listen` answers
//   a TCP and a UDP client on 127.0.0.2:<primary> (D6, D11); a port of the
//   range that is not the server's does not answer.
// - The admin enables the node's range; the owner still cannot add a port
//   (limit NULL); the admin sets the limit to 2; the owner adds one, makes it primary and
//   sees `config_pending_restart` ("Restart to apply changes" on the network
//   page); the running container keeps its old bindings (D7).
// - Restart → the new primary answers: specs/core-network-restart.spec.ts,
//   its own project at the end of the chain, so a failing restart does not
//   skip the later SPEC-0005 projects.
//
// The client runs where the address is published: harness/network.ts.

import {
  createServer,
  type ServerCreate,
  waitForInstallDone,
  waitForRuntime,
} from "../harness/eggs.ts";
import { NET_IP, NET_PORTS } from "../harness/coreops.ts";
import { expect, expectNoAxeViolations, login, test } from "../harness/fixtures.ts";
import {
  clientServer,
  expectBanner,
  listenOnConsole,
  ok,
  powerAction,
  probePort,
  refused,
  type ServerAllocation,
  serverAllocations,
  userId,
} from "../harness/network.ts";
import { eggIdByName } from "../harness/resources.ts";
import { readState } from "../harness/run-state.ts";
import { coreRoutes, coreUi, expectReflowAt320 } from "../harness/ui.ts";

test.describe.configure({ mode: "serial" });
// TASK-0264: every other server is deleted after each project (harness/cleanup.ts);
// with each project's own servers gone, the node's default memory admission
// suffices. This one stays for core-pages and core-network-restart, which
// deletes it.
test.use({ keepServers: ["e2e-core-network"] });

const NATIVE_EGG_NAME = "Halvo test server";
const SERVER_NAME = "e2e-core-network";
const LIMITS = { memory_mib: 256, cpu_percent: 100, disk_mib: 1024 };
/** The egg's default port (test/eggs/halvo-test-server.egg.json): the container port. */
const CONTAINER_PORT = 25565;

const shared: { serverId?: string; added?: ServerAllocation } = {};

function fromFlow<K extends keyof typeof shared>(key: K): NonNullable<(typeof shared)[K]> {
  const value = shared[key];
  if (value === undefined) {
    throw new Error(`${key} is missing: an earlier step of the network flow failed`);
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

const portOf = (listen: string) => Number(listen.slice(listen.lastIndexOf(":") + 1));

// AC: SPEC-0005 AC-36
test("AC-36: allocations on 127.0.0.2, auto allocation, a published port, limit, range and primary switch", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(10 * 60_000);
  const admin = await openSession("core-network-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const owner = await openSession("core-network-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");
  const node = nodeId();
  const url = state.panelURL;

  await test.step("the admin creates 127.0.0.2:25565-25570; daemon ports and ::1 are refused", async () => {
    const created = await ok<{ created: number; skipped: number }>(
      admin.page,
      url,
      "POST",
      `/api/application/nodes/${node}/allocations`,
      201,
      { ip: NET_IP, ports: [`${NET_PORTS.start}-${NET_PORTS.end}`], alias: null },
    );
    expect(created).toEqual({ created: NET_PORTS.end - NET_PORTS.start + 1, skipped: 0 });
    // T-C10, D3: the node's daemon API and SFTP ports, on any address.
    for (const port of [portOf(state.daemonListen), portOf(state.sftpListen)]) {
      expect(
        await refused(admin.page, url, "POST", `/api/application/nodes/${node}/allocations`, {
          ip: NET_IP,
          ports: [String(port)],
          alias: null,
        }),
        `daemon port ${port}`,
      ).toEqual({ status: 422, code: "validation_failed", pointer: "/ports/0" });
    }
    // D2: Docker cannot publish IPv6 loopback with the userland proxy off.
    expect(
      await refused(admin.page, url, "POST", `/api/application/nodes/${node}/allocations`, {
        ip: "::1",
        ports: [String(NET_PORTS.start)],
        alias: null,
      }),
    ).toEqual({ status: 422, code: "validation_failed", pointer: "/ip" });
  });

  await test.step("a server of the owner with auto allocation gets the lowest free port as primary", async () => {
    const body: ServerCreate & { allocations: unknown } = {
      name: SERVER_NAME,
      node_id: node,
      egg_id: await eggIdByName(admin.page, NATIVE_EGG_NAME),
      owner_id: await userId(admin.page, url, state.owner.email),
      limits: LIMITS,
      allocations: {
        auto: { ip: NET_IP, port_start: null, port_end: null, dedicated_ip: false, count: 1 },
      },
    };
    const { id } = await createServer(admin, url, body);
    shared.serverId = id;
    await waitForInstallDone(admin.page, id, 120_000);
    const server = await clientServer(owner.page, url, id);
    expect(server.access).toBe("owner");
    expect(server.primary_allocation).toMatchObject({ ip: NET_IP, port: NET_PORTS.start });
  });

  const id = fromFlow("serverId");

  await test.step("started, the test server answers on 127.0.0.2:<primary> over TCP and UDP", async () => {
    expect(await powerAction(owner.page, url, id, "start")).toMatchObject({ status: 202 });
    await waitForRuntime(owner.page, id, "running", 120_000);
    await listenOnConsole(owner, id, CONTAINER_PORT);
    await expectBanner(state, NET_IP, NET_PORTS.start, CONTAINER_PORT);
    // A port of the range that is not the server's is not published.
    expect(await probePort(state, "tcp", NET_IP, NET_PORTS.start + 1)).toBeNull();
  });

  await test.step("the admin enables the node's range; with limit NULL the owner still cannot add", async () => {
    const nodeView = await ok<{ auto_allocation?: unknown }>(
      admin.page,
      url,
      "PATCH",
      `/api/application/nodes/${node}`,
      200,
      {
        disk_overallocation_percent: null,
        memory_overallocation_percent: null,
        reserved_shared_cores: null,
        memory_reserve_mib: null,
        auto_allocation: { enabled: true, port_start: NET_PORTS.start, port_end: NET_PORTS.end },
      },
    );
    expect(nodeView.auto_allocation).toEqual({
      enabled: true,
      port_start: NET_PORTS.start,
      port_end: NET_PORTS.end,
    });
    // The range is open, so the refusal is the limit's (D8: NULL = no
    // self-service additions). With the range still disabled the panel
    // answers auto_allocation_unavailable first, which would hide the limit.
    expect(
      await refused(owner.page, url, "POST", `/api/client/servers/${id}/allocations`),
    ).toMatchObject({ status: 409, code: "allocation_limit_reached" });
  });

  await test.step("the admin sets the limit to 2", async () => {
    const view = await ok<{ server: { generation?: number }; generation?: number }>(
      admin.page,
      url,
      "GET",
      `/api/application/servers/${id}`,
      200,
    );
    const generation = view.generation ?? view.server.generation;
    expect(typeof generation, "AdminServer.generation").toBe("number");
    const result = await ok<{ allocation_limit: number | null }>(
      admin.page,
      url,
      "PATCH",
      `/api/application/servers/${id}/allocations`,
      200,
      { expected_generation: generation, add_ids: [], remove_ids: [], allocation_limit: 2 },
    );
    expect(result.allocation_limit).toBe(2);
  });

  await test.step("the owner adds a port and makes it primary: restart to apply", async () => {
    const added = await ok<ServerAllocation>(
      owner.page,
      url,
      "POST",
      `/api/client/servers/${id}/allocations`,
      201,
    );
    // D8: the lowest free port of the range on the primary's address.
    expect(added).toMatchObject({ ip: NET_IP, port: NET_PORTS.start + 1, primary: false });
    shared.added = added;
    const primary = await ok<ServerAllocation>(
      owner.page,
      url,
      "POST",
      `/api/client/servers/${id}/allocations/${added.id}/primary`,
      200,
    );
    expect(primary.primary).toBe(true);
    const list = await serverAllocations(owner.page, url, id);
    expect(list.filter((a) => a.primary).map((a) => a.port)).toEqual([NET_PORTS.start + 1]);
    expect(list.map((a) => a.port).sort()).toEqual([NET_PORTS.start, NET_PORTS.start + 1]);
    const server = await clientServer(owner.page, url, id);
    expect(server.primary_allocation).toMatchObject({ port: NET_PORTS.start + 1 });
    expect(server.config_pending_restart, "D7: applies at the next start").toBe(true);
    // Docker cannot change the published ports of a running container (D7).
    await expectBanner(state, NET_IP, NET_PORTS.start, CONTAINER_PORT);
    expect(await probePort(state, "tcp", NET_IP, NET_PORTS.start + 1)).toBeNull();
  });
});

// AC: SPEC-0005 AC-35
// AC: SPEC-0005 AC-36
test("AC-36, AC-35 (E): the network page marks the primary and says restart to apply", async ({
  run: state,
  openSession,
}) => {
  const id = fromFlow("serverId");
  const owner = await openSession("core-network-page", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");
  const { page } = owner;
  await page.goto(coreRoutes.network(id));
  const ui = coreUi(page);
  await expect(ui.primaryMarker).toBeVisible({ timeout: 30_000 });
  await expect(page.getByText(`${NET_IP}:${NET_PORTS.start + 1}`).first()).toBeVisible();
  await expect(ui.pendingRestart).toBeVisible();
  // Limit 2 is reached, but the client contract has no limit field: the
  // button is enabled until the panel answers allocation_limit_reached
  // (network-page.tsx). Not clicked here: client adds are rate limited to
  // 2/min per server and the flow above used both.
  await expect(ui.addPort).toBeVisible();
  await expectNoAxeViolations(page, "network page");
  await expectReflowAt320(page, "network page");
});
