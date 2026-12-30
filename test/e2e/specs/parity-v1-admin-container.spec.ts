// TASK-0610: the container knobs of an admin on a real container.
//
// What only the real stack shows: the values of one request to the panel are
// those of the container that Docker runs, and a change waits for the next
// start of a server that is running. Every value by itself is covered by Go
// tests of the panel and of the daemon. The server runs in shell mode, the
// only mode with a startup line of its own, so the daemon starts again with
// its image allowed.

import { expect, test } from "../harness/fixtures.ts";
import { ok, powerCommand, waitForCommand } from "../harness/network.ts";
import { clientServer } from "../harness/resources.ts";
import { abortEgg } from "../harness/v113.ts";
import {
  buildShellImage,
  changeNode,
  inspectServer,
  node,
  restartDaemon,
  settingsAnswered,
} from "../tools/parity-v1/admin-node.ts";
import {
  adminSession,
  cleanUp,
  consoleLines,
  importTestEgg,
  LIMITS,
  nonce,
  readyServer,
  type Schemas,
  startServer,
  url,
} from "../tools/parity-v1/stack.ts";

const MIB = 1024 * 1024;
const servers: string[] = [];
const eggs: string[] = [];
/** What the server prints with the line of its egg and with its own. */
const EGG_LINE = "motto from the egg";
const OWN_LINE = "own line, zone Asia/Tokyo, motto from the egg";
const OWN_STARTUP = [
  'trap "exit 0" ABRT',
  'echo "own line, zone $TZ, motto {{var.MOTTO}}"',
  'echo "Halvo shell server ready"',
  "while read -r line; do :; done",
].join("; ");
/** The settings of the node before this file changed them. */
let before: Schemas["NodeSettings"] | undefined;

test.afterAll(async ({ openSession }) => {
  const admin = await adminSession(openSession, "admin-container-clean");
  await cleanUp(admin, { servers, eggs });
  if (before !== undefined) {
    await changeNode(admin, {
      pids: before.pids ?? null,
      tmpfs_size_mib: before.tmpfs_size_mib ?? null,
      dns_servers: before.dns_servers ?? null,
    });
  }
  await restartDaemon(admin);
});

test("the settings of a server and its node are those of its container, a change after a restart", async ({
  openSession,
}) => {
  const admin = await adminSession(openSession, "admin-container");
  await buildShellImage();
  await restartDaemon(admin, { shellImage: true });
  const egg = await importTestEgg(admin, "", {
    ...abortEgg(),
    name: `Parity shell server ${nonce()}`,
  });
  eggs.push(egg.id);
  before = (await node(admin)).settings as Schemas["NodeSettings"];
  await changeNode(admin, {
    pids: 300,
    tmpfs_size_mib: 48,
    dns_servers: ["192.0.2.53"],
  });
  await settingsAnswered(admin, "applied");

  const id = await readyServer(admin, "parity-container", {
    egg_id: egg.id,
    variables: [{ env_name: "MOTTO", value: "from the egg" }],
    limits: { ...LIMITS, swap_mib: 64 },
    container_settings: {
      docker_labels: [{ key: "network", value: "lobby" }],
      tmpfs_exec: true,
    },
    timezone: "Asia/Tokyo",
    startup_command: OWN_STARTUP,
  } as Partial<Schemas["ServerCreateRequest"]>);
  servers.push(id);
  await startServer(admin, id);

  const first = await inspectServer(id);
  expect(first.HostConfig).toMatchObject({
    Memory: LIMITS.memory_mib * MIB,
    MemorySwap: (LIMITS.memory_mib + 64) * MIB,
    PidsLimit: 300,
    Dns: ["192.0.2.53"],
    Tmpfs: { "/tmp": "exec,nosuid,nodev,size=48m" },
  });
  expect(first.Config.Labels).toMatchObject({ network: "lobby", "halvo.server_id": id });
  const said = await consoleLines(admin, id);
  expect(said).toContain(OWN_LINE);
  expect(said).not.toContain(EGG_LINE);

  const generation = async () => (await clientServer(admin.page, id)).generation;
  await ok(admin.page, url(), "PATCH", `/api/application/servers/${id}/startup`, 200, {
    expected_generation: await generation(),
    startup_command: null,
  });
  await ok(admin.page, url(), "PATCH", `/api/application/servers/${id}/resources`, 202, {
    expected_generation: await generation(),
    limits: { ...LIMITS, swap_mib: 0, pids: 128 },
    cpu: null,
    jvm: null,
    confirm_unlimited_cpu_contention: false,
    container_settings: { docker_labels: [], tmpfs_size_mib: 32 },
  });
  // The startup line alone asks for a restart. The limits go to the node with a
  // command of their own, which a restart does not wait for.
  await expect
    .poll(
      async () => {
        const s = await clientServer(admin.page, id);
        return [s.pending_resource_update ?? null, s.config_pending_restart];
      },
      { message: "the node has the limits, the panel asks for a restart", timeout: 60_000 },
    )
    .toEqual([null, true]);
  const running = await inspectServer(id);
  expect(running.Id, "a change does not restart the server").toBe(first.Id);
  expect(running.HostConfig.Tmpfs).toEqual(first.HostConfig.Tmpfs);
  expect(running.HostConfig.PidsLimit).toBe(300);

  const command = await powerCommand(admin.page, url(), id, "restart");
  const after = await waitForCommand(admin.page, url(), id, command, 120_000);
  expect(after.config_pending_restart).toBe(false);
  const second = await inspectServer(id);
  expect(second.Id).not.toBe(first.Id);
  expect(second.HostConfig).toMatchObject({
    Memory: LIMITS.memory_mib * MIB,
    MemorySwap: LIMITS.memory_mib * MIB,
    PidsLimit: 128,
    Dns: ["192.0.2.53"],
    Tmpfs: { "/tmp": "noexec,nosuid,nodev,size=32m" },
  });
  expect(second.Config.Labels).not.toHaveProperty("network");
  expect(await consoleLines(admin, id), "the line of the egg again").toContain(EGG_LINE);
});
