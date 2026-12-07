// SPEC-0013 AC-07 (TASK-0126, D1–D3, D23, D29, D32, D33; T-N01, T-N02,
// S-15): the macvlan smoke test end to end on the shipped panel and the root
// daemon (`task e2e:network`, sudo node mode, the D29 veth topology of
// harness/macvlan.ts; halvod runs with --macvlan-parent halvo-mvp0).
//
// - The admin sets the node's pool (D1, D28): the daemon creates the
//   network halvo-macvlan and the parent filter `netdev halvo_macvlan`
//   before any server starts (D2, D23).
// - Two servers of the owner from the native egg are switched to macvlan
//   (D3, D32(3)): each gets one pool address as its only allocation (kind
//   macvlan); force_outgoing_ip is refused for them. Both start inside
//   their sandbox (D4).
// - Probes from server A (the test server's `dial`, over a console socket):
//   an internet-like address behind the gateway answers (S-15: other
//   outgoing traffic stays open) and so does A's own loopback (RCON, local
//   backends, D24); the daemon's API port, the SFTP port and the panel's
//   port on both host addresses through the gateway (negative case 1), the
//   metadata address, server B directly at L2 (macvlan_mode=private, D2)
//   and server B routed through the gateway (D29) are unreachable.
// - Where the frames are dropped (review F1): a counter table in the
//   gateway netns counts server A's packets that reach the LAN, per
//   destination, before any routing; it must count A's internet-like
//   traffic and nothing towards server B, the host or the metadata address,
//   so the probes cannot pass for a reason on the return path (both servers
//   route the other through the gateway, as TASK-0121's root suite does).
// - Positive controls: every unreachable host target answers the same probe
//   from a pool-range address of the gateway netns (review F2), and server
//   B answers the gateway's own address, so the path is open and only
//   SPEC-0013's layers drop server A's frames.
// - Negative control (HALVO_E2E_MACVLAN_NEGATIVE_CONTROL=1, by hand only):
//   the harness removes the parent filter and both guard tables before the
//   routed probes; then the gateway must count A's frames to B and to the
//   host, and the daemon must quarantine both servers (D6).
//
// The layer-by-layer proof (each layer alone, tampering, quarantine, the
// pidfd race, restarts) is TASK-0121's root suite (AC-02); this flow is the
// shipped stack's smoke test.

import { expect, login, type Session, test } from "../harness/fixtures.ts";
import { createServer, waitForInstallDone, waitForRuntime } from "../harness/eggs.ts";
import { NATIVE_EGG_NAME } from "../harness/auth.ts";
import {
  inPoolRange,
  lanBanner,
  lanProbe,
  type Listeners,
  loadProbeCounters,
  MACVLAN_NETWORK,
  MV,
  negativeControlFromEnv,
  PARENT_TABLE,
  POOL,
  readProbeCounters,
  removeMacvlanLayers,
  routeThroughGateway,
  sandboxPid,
  serverPortBindings,
  startListeners,
} from "../harness/macvlan.ts";
import {
  clientServer,
  ok,
  refused,
  serverAllocations,
  userId,
} from "../harness/network.ts";
import { rootArgv } from "../harness/node.ts";
import { capture } from "../harness/proc.ts";
import { eggIdByName } from "../harness/resources.ts";
import { type RunState, readState } from "../harness/run-state.ts";
import { consoleProbe, DIAL_ANSWER } from "../harness/scheddb.ts";

test.describe.configure({ mode: "serial" });

const LIMITS = { memory_mib: 256, cpu_percent: 100, disk_mib: 1024 };
/** The test server's `listen` ports in A (loopback check) and B (pool-to-pool target). */
const A_PORT = 25575;
const B_PORT = 25576;
/** Listeners in the gateway netns: an internet-like service and the metadata service. */
const INTERNET_PORT = 8080;
const METADATA_PORT = 80;

const servers = { a: "", b: "" };
const negative = negativeControlFromEnv();
const addresses = { a: "", b: "" };

const portOf = (listen: string) => Number(listen.slice(listen.lastIndexOf(":") + 1));

function nodeId(): string {
  const id = readState().nodeId;
  if (id === undefined) throw new Error("no node in the run state: the M1 flow did not enroll one");
  return id;
}

/** The host's ports a tenant must never reach (S-15): daemon API, SFTP, panel. */
function hostPorts(state: RunState): Array<{ name: string; port: number }> {
  return [
    { name: "daemon API", port: portOf(state.daemonListen) },
    { name: "SFTP", port: portOf(state.sftpListen) },
    { name: "panel", port: Number(new URL(state.panelURL).port) },
  ];
}

async function rootCapture(state: RunState, command: string, args: string[]): Promise<string> {
  const [program, argv] = rootArgv(state.node, command, args);
  return capture(program, argv, { log: "macvlan-probe.log", timeoutMs: 30_000 });
}

/** `dial ip:port` from server A: true for "dial ok". */
async function dialFromA(owner: Session, target: string): Promise<boolean> {
  const answer = await consoleProbe(owner.page, servers.a, `dial ${target}`, DIAL_ANSWER);
  return answer === "dial ok";
}

// AC: SPEC-0013 AC-07
test("AC-07 setup: the pool, two macvlan servers, the parent filter before any start", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(10 * 60_000);
  const url = state.panelURL;
  const node = nodeId();
  const admin = await openSession("network-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");

  await test.step("D1, D28: the admin sets the node's pool; the daemon installs D2 and D23", async () => {
    const res = await admin.page.request.patch(`/api/application/nodes/${node}`, {
      headers: { Origin: url },
      data: {
        disk_overallocation_percent: null,
        memory_overallocation_percent: null,
        reserved_shared_cores: null,
        memory_reserve_mib: null,
        macvlan: { pool: POOL },
      },
    });
    expect(res.status(), "set the macvlan pool").toBe(200);
    const view = await ok<{ settings: { macvlan: unknown } }>(
      admin.page,
      url,
      "GET",
      `/api/application/nodes/${node}`,
      200,
    );
    expect(view.settings.macvlan).toEqual(POOL);
    // The push of ApplyNodeSettings (SPEC-0007 D67) reaches the daemon.
    await expect
      .poll(
        async () =>
          (
            await capture(
              "docker",
              ["network", "ls", "--quiet", "--filter", `name=^${MACVLAN_NETWORK}$`],
              { log: "macvlan-probe.log", timeoutMs: 30_000 },
            )
          ).trim() !== "",
        { message: `the daemon creates ${MACVLAN_NETWORK}`, timeout: 60_000 },
      )
      .toBe(true);
    const parent = await rootCapture(state, "nft", ["list", "table", ...PARENT_TABLE]);
    expect(parent, "the parent-device egress filter (D23)").toContain(
      `hook egress device "${MV.parent}"`,
    );
  });

  await test.step("D3, D32(3): two servers of the owner switch to macvlan", async () => {
    const eggId = await eggIdByName(admin.page, NATIVE_EGG_NAME);
    const ownerId = await userId(admin.page, url, state.owner.email);
    for (const key of ["a", "b"] as const) {
      const { id } = await createServer(admin, url, {
        name: `e2e-macvlan-${key}`,
        node_id: node,
        egg_id: eggId,
        owner_id: ownerId,
        limits: LIMITS,
      });
      await waitForInstallDone(admin.page, id, 120_000);
      const { generation } = await clientServer(admin.page, url, id);
      await ok(admin.page, url, "PATCH", `/api/application/servers/${id}/startup`, 200, {
        expected_generation: generation,
        network_mode: "macvlan",
      });
      servers[key] = id;
    }
    const owner = await openSession("network-owner-setup", { access: "nonPrivileged" });
    await login(owner, state.owner, "owner-password");
    for (const key of ["a", "b"] as const) {
      const allocations = await serverAllocations(owner.page, url, servers[key]);
      expect(allocations, `server ${key}: one allocation`).toHaveLength(1);
      const [only] = allocations as Array<{ ip: string; primary: boolean; kind?: string }>;
      expect(only?.kind, `server ${key}: a macvlan allocation`).toBe("macvlan");
      expect(only?.primary).toBe(true);
      expect(inPoolRange(only?.ip ?? ""), `server ${key}: ${only?.ip} in ${POOL.ip_range}`).toBe(
        true,
      );
      addresses[key] = only?.ip ?? "";
    }
    expect(addresses.a).not.toBe(addresses.b);
    expect([addresses.a, addresses.b], "the gateway's pool source is no server's").not.toContain(
      MV.poolSource,
    );
    // D3: no forced egress address for a macvlan server.
    const { generation } = await clientServer(admin.page, url, servers.a);
    expect(
      await refused(admin.page, url, "PATCH", `/api/application/servers/${servers.a}/allocations`, {
        expected_generation: generation,
        add_ids: [],
        remove_ids: [],
        force_outgoing_ip: true,
      }),
    ).toMatchObject({ status: 422, code: "force_outgoing_ip_macvlan" });

    for (const key of ["a", "b"] as const) {
      await ok(owner.page, url, "POST", `/api/client/servers/${servers[key]}/power`, 202, {
        action: "start",
      });
    }
    for (const key of ["a", "b"] as const) {
      await waitForRuntime(owner.page, servers[key], "running", 180_000);
      // D4: the server runs inside its Halvo-owned sandbox.
      expect(await sandboxPid(servers[key])).toBeGreaterThan(1);
      // D3: no host port is published for a macvlan server.
      expect(await serverPortBindings(servers[key]), `server ${key}: port bindings`).toEqual([]);
    }
  });
});

// AC: SPEC-0013 AC-07
test("AC-07 (D29, negative case 1): from a macvlan server only the outside answers", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(10 * 60_000);
  expect(servers.a, "the setup test created the servers").not.toBe("");
  const owner = await openSession("network-owner-probes", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");

  const hostTargets = hostPorts(state).flatMap(({ name, port }) => [
    { name: `${name} port on the host's LAN address`, ip: MV.hostLan, port },
    { name: `${name} port on the host's other address`, ip: MV.hostOther, port },
  ]);
  const listeners: Listeners[] = [];
  try {
    // Stand-ins on the host's addresses at the real services' ports (the
    // services themselves listen on loopback in --dev), and the LAN's
    // internet-like and metadata services.
    listeners.push(
      await startListeners(
        state,
        "host",
        hostTargets.map((t) => `${t.ip}:${t.port}`),
      ),
      await startListeners(state, "lan", [
        `${MV.internet}:${INTERNET_PORT}`,
        `${MV.metadata}:${METADATA_PORT}`,
      ]),
    );
    expect(
      await consoleProbe(owner.page, servers.b, `listen ${B_PORT}`, /^listen (ok|failed)/),
    ).toBe(`listen ok ${B_PORT}`);
    expect(
      await consoleProbe(owner.page, servers.a, `listen ${A_PORT}`, /^listen (ok|failed)/),
    ).toBe(`listen ok ${A_PORT}`);

    await test.step("positive controls: the host targets answer a pool source, B the gateway", async () => {
      for (const t of hostTargets) {
        expect(await lanProbe(state, t.ip, t.port, MV.poolSource), t.name).toBe(
          lanBanner(t.ip, t.port),
        );
      }
      expect(await lanProbe(state, MV.metadata, METADATA_PORT), "metadata").toBe(
        lanBanner(MV.metadata, METADATA_PORT),
      );
      expect(await lanProbe(state, addresses.b, B_PORT), "server B from the LAN").toBe(
        `halvo-test-server tcp ${B_PORT}`,
      );
    });

    await test.step("S-15: outside and own loopback stay open", async () => {
      expect(await dialFromA(owner, `${MV.internet}:${INTERNET_PORT}`), "internet-like").toBe(true);
      expect(await dialFromA(owner, `127.0.0.1:${A_PORT}`), "A's own loopback").toBe(true);
    });

    await test.step("T-N02 (D2): server B directly at L2 is unreachable", async () => {
      expect(await dialFromA(owner, `${addresses.b}:${B_PORT}`), "B directly").toBe(false);
    });

    // Every host address and the other server through the LAN gateway, on
    // both sides (as TASK-0121's root suite): the frames leave halvo-mvp0
    // towards the gateway, which would route them back.
    await routeThroughGateway(state, servers.a, MV.hostLan);
    await routeThroughGateway(state, servers.a, addresses.b);
    await routeThroughGateway(state, servers.b, addresses.a);
    await loadProbeCounters(state, addresses.a, addresses.b, B_PORT, INTERNET_PORT);

    if (negative) {
      await test.step("negative control: without the parent filter and the guards the probes see A's frames", async () => {
        await removeMacvlanLayers(state, [servers.a, servers.b]);
        // Right away: the daemon quarantines at its next check (≤ 10 s, D6).
        const toB = await dialFromA(owner, `${addresses.b}:${B_PORT}`);
        const toHost = await dialFromA(owner, `${MV.hostOther}:${portOf(state.daemonListen)}`);
        const counters = await readProbeCounters(state);
        test.info().annotations.push({
          type: "negative control",
          description: JSON.stringify({ toB, toHost, counters }),
        });
        expect(counters["a-to-b"], "A's frames to B reach the gateway").toBeGreaterThan(0);
        expect(counters["a-to-host"], "A's frames to the host reach the gateway").toBeGreaterThan(0);
        for (const key of ["a", "b"] as const) {
          // D6: the deviation quarantines both servers.
          await waitForRuntime(owner.page, servers[key], "offline", 60_000);
        }
      });
      return;
    }

    await test.step("T-N01, negative case 1: the host's ports through the gateway are unreachable", async () => {
      for (const t of hostTargets) {
        expect(await dialFromA(owner, `${t.ip}:${t.port}`), t.name).toBe(false);
      }
      expect(await dialFromA(owner, `${MV.metadata}:${METADATA_PORT}`), "metadata").toBe(false);
    });

    await test.step("T-N02 (D29): server B routed through the gateway is unreachable", async () => {
      expect(await dialFromA(owner, `${addresses.b}:${B_PORT}`), "B via the gateway").toBe(false);
      // The same path still carries A's outside traffic.
      expect(await dialFromA(owner, `${MV.internet}:${INTERNET_PORT}`), "internet-like").toBe(true);
    });

    await test.step("D23, D29: no frame of A towards B, the host or the metadata left the host", async () => {
      const counters = await readProbeCounters(state);
      expect(counters["a-to-internet"], "A's internet-like traffic reached the gateway").toBeGreaterThan(
        0,
      );
      expect(
        { b: counters["a-to-b"], host: counters["a-to-host"], metadata: counters["a-to-metadata"] },
        "A's dropped frames never reached the gateway",
      ).toEqual({ b: 0, host: 0, metadata: 0 });
    });
  } finally {
    for (const l of listeners) await l.stop();
  }
});

// AC: SPEC-0013 AC-07
test("AC-07: the macvlan servers stop; their sandboxes go with them (D7)", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(5 * 60_000);
  expect(servers.a, "the setup test created the servers").not.toBe("");
  const url = state.panelURL;
  const owner = await openSession("network-owner-stop", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");
  for (const key of ["a", "b"] as const) {
    // The negative control's quarantine has already stopped both servers.
    if (negative) continue;
    await ok(owner.page, url, "POST", `/api/client/servers/${servers[key]}/power`, 202, {
      action: "stop",
    });
  }
  for (const key of ["a", "b"] as const) {
    await waitForRuntime(owner.page, servers[key], "offline", 120_000);
    await expect
      .poll(
        async () =>
          (
            await capture(
              "docker",
              ["ps", "--quiet", "--filter", `name=^halvo-net-${servers[key]}$`],
              { log: "macvlan-probe.log", timeoutMs: 30_000 },
            )
          ).trim(),
        { message: `server ${key}: the sandbox stops after the server`, timeout: 60_000 },
      )
      .toBe("");
  }
});
