// TASK-0674 AC-03: the features of NodeLink v1.13 through the panel on a real
// daemon, one server for each group of them, in one run.
//
// - The daemon of the run starts again with the consent of its operator for
//   custom networks and for mounts below the server's directory. It also has
//   --allow-host-network, but the panel runs on the same host: the mode must
//   stay closed (S-15), for the panel and for a request.
// - Daemon settings: the panel moves the SFTP listener and sets the time zone;
//   what the operator set with a flag stays locked. The crash defaults of the
//   node reach a server that has none of its own.
// - "shell": shell mode with a value that a shell would run, an installer that
//   writes outside the server's directory, a config file named by a variable,
//   an edit that keeps a part of the value, Hytale's sign-in as far as it goes
//   without an account, a backup downloaded in two ranges, and the stop signal
//   of the image.
// - "abort": SIGABRT, two crashes in a row under a lock window of zero, and no
//   autostart.
// - "kill": SIGKILL, a Docker network of the operator, a mount below the
//   server's directory. The node container of macOS cannot have mounts: there
//   the node does not report the consent, and the panel refuses the mount.
// - A restart of the daemon keeps the servers. After a restart of the host the
//   servers that ran start again, except the one without autostart, and a
//   mount that the operator no longer allows is left out and named.

import { createHash } from "node:crypto";
import type { Page } from "@playwright/test";
import {
  admitBackupOperation,
  type Backup,
  backupPath,
  type DownloadGrant,
  exchangeBackupGrant,
  exportSession,
  waitForBackup,
} from "../harness/backups.ts";
import { NET_IP } from "../harness/coreops.ts";
import { startDaemon, stopDaemon } from "../harness/daemon.ts";
import {
  confirmPreview,
  createServer,
  importPreview,
  type ServerCreate,
  waitForInstallDone,
  waitForRuntime,
} from "../harness/eggs.ts";
import { filesToken, readContent } from "../harness/files.ts";
import { expect, expectNoAxeViolations, login, type Session, test } from "../harness/fixtures.ts";
import {
  clientServer,
  expectBanner,
  ok,
  powerAction,
  probePort,
  refused,
  userId,
  waitForCoreServer,
} from "../harness/network.ts";
import { readState, registerSecret, type RunState, updateState } from "../harness/run-state.ts";
import { consoleProbe } from "../harness/scheddb.ts";
import { consoleInput, consoleReady, featureUi, routes } from "../harness/ui.ts";
import {
  abortEgg,
  canMount,
  customNetworkName,
  DEFAULT_SFTP_LISTEN,
  HOSTILE_MOTTO,
  HYTALE_CODE,
  HYTALE_LINE,
  killContainers,
  killEgg,
  MOUNT_FILE,
  mountSource,
  newBootID,
  prepareV113,
  readOnNode,
  runningContainers,
  shellEgg,
  STOPPED_BY,
  type V113Flags,
} from "../harness/v113.ts";

test.describe.configure({ mode: "serial" });

const LIMITS = { memory_mib: 256, cpu_percent: 100, disk_mib: 1024 };
const CONTAINER_PORT = 25565;
/** The allocation of the server on the operator's network; no other flow has it. */
const CUSTOM_PORT = 25590;
const TIME_ZONE = "Asia/Tokyo";
/** Below the server's directory, so it needs the consent of the operator. */
const MOUNT_TARGET = "/home/container/arenas";

const servers = { shell: "", abort: "", kill: "" };
let killEggId = "";

const nodeId = (): string => {
  const id = readState().nodeId;
  if (id === undefined) throw new Error("no node in the run state: the M1 flow did not enroll one");
  return id;
};
const nodePath = () => `/api/application/nodes/${nodeId()}`;

interface NodeView {
  status: string;
  last_seen_at: string | null;
  host_network_allowed: boolean | null;
  custom_networks: Array<{ name: string; driver: string }> | null;
  data_mount_targets_allowed: boolean | null;
}

interface DaemonSettings {
  configured: Record<string, unknown>;
  effective: Array<{ name: string; value: string | null; source: string; locked: boolean }> | null;
  status: string;
  open_listeners: Array<{ field: string; address: string }>;
}

/** The fields of the client view that this flow reads besides CoreServer. */
interface ServerView {
  last_exit?: { reason: string; exit_code: number | null } | null;
  pending_start?: { reason: string } | null;
  crash_locked?: boolean;
  last_crash?: { at: string; exit_code: number; decision: string } | null;
}

type OpenSession = (
  name: string,
  opts: { access: "privileged" | "nonPrivileged" },
) => Promise<Session>;

async function adminSession(open: OpenSession, state: RunState, name: string): Promise<Page> {
  const admin = await open(name, { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  return admin.page;
}

async function ownerSession(open: OpenSession, state: RunState, name: string): Promise<Page> {
  const owner = await open(name, { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");
  return owner.page;
}

const view = (page: Page, url: string, id: string) =>
  clientServer(page, url, id) as Promise<ServerView>;

/** Starts halvod with the flags and waits until the panel hears from it again. */
async function startWith(page: Page, url: string, flags: V113Flags): Promise<NodeView> {
  updateState((s) => {
    s.v113 = flags;
  });
  const since = Date.now();
  const { child } = startDaemon(readState());
  const { pid } = child;
  if (pid === undefined) throw new Error("halvod run did not start");
  updateState((s) => {
    s.daemonPid = pid;
  });
  let node: NodeView | undefined;
  await expect
    .poll(
      async () => {
        if (child.exitCode !== null) throw new Error("halvod ended, see halvod-run.log");
        node = await ok<NodeView>(page, url, "GET", nodePath(), 200);
        return node.status === "online" && Date.parse(node.last_seen_at ?? "") >= since;
      },
      { message: "the node is online again", timeout: 120_000, intervals: [500, 1000] },
    )
    .toBe(true);
  return node as NodeView;
}

const daemonSettings = (page: Page, url: string) =>
  ok<DaemonSettings>(page, url, "GET", `${nodePath()}/daemon-settings`, 200);

async function importEgg(admin: Page, egg: Record<string, unknown>): Promise<string> {
  const preview = await importPreview(admin, { paste: JSON.stringify(egg, null, 2) });
  expect(preview.error_count, JSON.stringify(preview.issues)).toBe(0);
  return (await confirmPreview(admin)).id;
}

/** Creates a server of the owner and waits for its installer. */
async function newServer(
  admin: Page,
  state: RunState,
  eggId: string,
  body: Omit<ServerCreate, "node_id" | "egg_id" | "owner_id" | "limits"> & Record<string, unknown>,
): Promise<string> {
  const { id } = await createServer({ page: admin } as Session, state.panelURL, {
    ...body,
    node_id: nodeId(),
    egg_id: eggId,
    owner_id: await userId(admin, state.panelURL, state.owner.email),
    limits: LIMITS,
  });
  const done = await waitForInstallDone(admin, id, 180_000);
  expect(done.server.provisioning).toBe("ready");
  expect(["succeeded", "skipped"], done.install.log_tail.join("\n")).toContain(done.install.state);
  return id;
}

async function start(page: Page, url: string, id: string): Promise<void> {
  expect(await powerAction(page, url, id, "start")).toMatchObject({ status: 202 });
  await waitForRuntime(page, id, "running", 120_000);
}

async function stop(page: Page, url: string, id: string): Promise<ServerView["last_exit"]> {
  expect(await powerAction(page, url, id, "stop")).toMatchObject({ status: 202 });
  await waitForRuntime(page, id, "offline", 60_000);
  return (await view(page, url, id)).last_exit;
}

const file = async (page: Page, url: string, id: string, path: string): Promise<string> =>
  (await readContent(await filesToken(page, url, id, "read"), path)).toString("utf8").trimEnd();

/** Types one line on the open console page. */
async function typeLine(page: Page, line: string): Promise<void> {
  await consoleInput(page).fill(line);
  await consoleInput(page).press("Enter");
}

test("the operator's flags reach the panel, and host networking stays closed next to the panel", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(6 * 60_000);
  const url = state.panelURL;
  const admin = await adminSession(openSession, state, "v113-admin-setup");
  await stopDaemon(readState());
  await prepareV113(state);
  let node = await startWith(admin, url, {
    customNetwork: customNetworkName(state),
    dataMountTargets: true,
  });
  // The node is online before it reports its flags, all of them in one message.
  await expect
    .poll(
      async () => {
        node = await ok<NodeView>(admin, url, "GET", nodePath(), 200);
        return node.custom_networks;
      },
      { message: "the node reports the operator's network", timeout: 60_000 },
    )
    .toEqual([expect.objectContaining({ name: customNetworkName(state), driver: "bridge" })]);
  expect(node.data_mount_targets_allowed).toBe(canMount(state));
  expect(node.host_network_allowed, "the panel is on an address of this node").toBe(false);
  killEggId = await importEgg(admin, killEgg());
  const create = {
    name: "e2e-v113-host",
    egg: "egg_id",
    egg_id: killEggId,
    node_id: nodeId(),
    limits: LIMITS,
  };
  expect(
    await refused(admin, url, "POST", "/api/application/servers", {
      ...create,
      network_mode: "host",
    }),
  ).toMatchObject({ status: 422, code: "network_mode_unavailable" });
  expect(
    await refused(admin, url, "POST", "/api/application/servers", {
      ...create,
      network_mode: "custom",
      network_name: "bridge",
    }),
    "a network that the operator did not name",
  ).toMatchObject({ status: 422 });
});

test("daemon settings from the panel: SFTP moves, the time zone changes, a flag stays locked", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(3 * 60_000);
  const url = state.panelURL;
  const admin = await adminSession(openSession, state, "v113-admin-settings");
  const [host, port] = [
    state.sftpListen.split(":")[0] ?? "",
    Number(state.sftpListen.split(":")[1]),
  ];
  expect(await probePort(state, "tcp", host, port), "nothing listens there yet").toBeNull();

  await ok(admin, url, "PATCH", `${nodePath()}/daemon-settings`, 200, {
    sftp_listen: state.sftpListen,
    timezone: TIME_ZONE,
  });
  let settings: DaemonSettings | undefined;
  await expect
    .poll(
      async () => {
        settings = await daemonSettings(admin, url);
        return settings.status;
      },
      { message: "the node applied the settings", timeout: 60_000 },
    )
    .toBe("applied");
  // The node answers first; the values in force come with its next connection,
  // which a moved listener needs.
  const row = (name: string) => settings?.effective?.find((r) => r.name === name);
  await expect
    .poll(
      async () => {
        settings = await daemonSettings(admin, url);
        return row("sftp_listen");
      },
      { message: "the node reports the values in force", timeout: 60_000 },
    )
    .toMatchObject({ value: state.sftpListen, source: "remote" });
  expect(row("timezone")).toMatchObject({ value: TIME_ZONE, source: "remote", locked: false });
  expect(row("listen")).toMatchObject({ value: state.daemonListen, source: "flag", locked: true });
  expect(settings?.open_listeners).toEqual([
    expect.objectContaining({ field: "sftp_listen", address: DEFAULT_SFTP_LISTEN }),
  ]);
  await expect
    .poll(() => probePort(state, "tcp", host, port), { message: "SFTP answers", timeout: 30_000 })
    .toMatch(/^SSH-2\.0-/);
  expect(
    await refused(admin, url, "PATCH", `${nodePath()}/daemon-settings`, { listen: "127.0.0.1:9" }),
  ).toMatchObject({ status: 409, code: "remote_settings_disabled" });

  // A window of zero never locks a server; the default is 60 s.
  await ok(admin, url, "PATCH", nodePath(), 200, {
    disk_overallocation_percent: null,
    memory_overallocation_percent: null,
    reserved_shared_cores: null,
    memory_reserve_mib: null,
    crash_defaults: { enabled: true, clean_exit_is_crash: true, lock_seconds: 0, excerpt_lines: 5 },
  });
});

test("shell mode: values stay data, a writable installer, a config path and a pattern, Hytale's sign-in", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(8 * 60_000);
  const url = state.panelURL;
  const admin = await adminSession(openSession, state, "v113-admin-shell");
  servers.shell = await newServer(admin, state, await importEgg(admin, shellEgg()), {
    name: "e2e-v113-shell",
    variables: [{ env_name: "MOTTO", value: HOSTILE_MOTTO }],
    backup_limit: 1,
  });
  const id = servers.shell;
  const owner = await ownerSession(openSession, state, "v113-owner-shell");
  expect(await file(owner, url, id, "tool-version.txt"), "the installer's own layer").toBe("v113");
  expect(await file(owner, url, id, "maps/harbour.cfg")).toBe("bind=0.0.0.0:1000\nslots=8");
  await start(owner, url, id);

  await owner.goto(routes.server(id));
  await consoleReady(owner);
  await expect(owner.getByText(`motto ${HOSTILE_MOTTO}`, { exact: true }).first()).toBeVisible();
  await expect(owner.getByText(`zone ${TIME_ZONE}`, { exact: true }).first()).toBeVisible();
  expect(
    await file(owner, url, id, "maps/harbour.cfg"),
    "the address stays, the port is the server's; a value that does not match stays",
  ).toBe(`bind=0.0.0.0:${CONTAINER_PORT}\nslots=8`);

  await test.step("the owner gets the link of the sign-in, built by the panel", async () => {
    const ui = featureUi(owner);
    expect(await ui.notice("hytale_oauth").count()).toBe(0);
    await typeLine(owner, HYTALE_LINE);
    await expect(ui.notice("hytale_oauth")).toBeVisible({ timeout: 30_000 });
    await ui.review("hytale_oauth").click();
    const dialog = ui.dialog("hytale_oauth");
    await expect(dialog.locator("[data-user-code]")).toHaveText(HYTALE_CODE);
    await expect(dialog.getByRole("link", { name: /open the hytale page/i })).toHaveAttribute(
      "href",
      `https://oauth.accounts.hytale.com/oauth2/device/verify?user_code=${HYTALE_CODE}`,
    );
    await expectNoAxeViolations(owner, "the Hytale dialog");
    await owner.keyboard.press("Escape");
  });

  // The image asks for SIGQUIT; the egg's native stop leaves that to Docker.
  expect(await stop(owner, url, id)).toEqual(
    expect.objectContaining({ reason: "stopped", exit_code: 0 }),
  );
  expect(await file(owner, url, id, STOPPED_BY)).toBe("SIGQUIT");
});

test("a backup is downloaded in two ranges", async ({ run: state, openSession }) => {
  test.setTimeout(6 * 60_000);
  const url = state.panelURL;
  const admin = await adminSession(openSession, state, "v113-admin-backup");
  const targets = "/api/application/backup-targets";
  const known = await ok<{ data: Array<{ id: string; kind: string }> }>(
    admin,
    url,
    "GET",
    targets,
    200,
  );
  const target =
    known.data.find((t) => t.kind === "node_local") ??
    (await ok<{ id: string }>(admin, url, "POST", targets, 201, {
      name: "E2E v1.13 local",
      kind: "node_local",
    }));
  await ok(admin, url, "PUT", `${nodePath()}/backup-target`, 200, { target_id: target.id });
  const owner = await ownerSession(openSession, state, "v113-owner-backup");
  const id = servers.shell;
  const created = await admitBackupOperation<Backup>(owner, url, "POST", backupPath(id), {});
  await waitForBackup(owner, url, id, created.id);
  const path = backupPath(id, created.id);
  const asked = await admitBackupOperation<DownloadGrant>(owner, url, "POST", `${path}/download`);
  let grant = asked;
  await expect
    .poll(
      async () => {
        grant = await ok<DownloadGrant>(
          owner,
          url,
          "GET",
          `${path}/downloads/${asked.download_id}`,
          200,
        );
        if (grant.token !== null) registerSecret("backup-download-token", grant.token);
        return grant.state;
      },
      { message: "the export of the backup", timeout: 120_000, intervals: [250, 500, 1000] },
    )
    .toBe("ready");
  const size = grant.size_bytes ?? 0;
  expect(grant.resumable, "an export, not a stream").toBe(true);
  expect(size, "world.bin does not compress").toBeGreaterThan(3 * 1024 * 1024);

  const { url: session, cookie } = exportSession(grant, await exchangeBackupGrant(grant));
  const get = (method: string, headers: Record<string, string> = {}) =>
    fetch(session, { method, headers: { Cookie: cookie, ...headers }, redirect: "error" });

  const head = await get("HEAD");
  expect([
    head.status,
    head.headers.get("accept-ranges"),
    head.headers.get("content-length"),
  ]).toEqual([200, "bytes", String(size)]);
  const etag = head.headers.get("etag") ?? "";
  expect(etag).toBe(`"sha256-${grant.sha256}"`);
  const half = Math.floor(size / 2);
  const hash = createHash("sha256");
  for (const [from, to] of [
    [0, half - 1],
    [half, size - 1],
  ] as const) {
    const part = await get("GET", { Range: `bytes=${from}-${to}`, "If-Range": etag });
    expect(part.status).toBe(206);
    expect(part.headers.get("content-range")).toBe(`bytes ${from}-${to}/${size}`);
    hash.update(Buffer.from(await part.arrayBuffer()));
  }
  expect(hash.digest("hex"), "both parts together are the export").toBe(grant.sha256);
  expect((await fetch(session, { redirect: "error" })).status, "the session needs its cookie").toBe(
    404,
  );
});

test("SIGABRT stops a server, and a lock window of zero restarts it after two crashes in a row", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(6 * 60_000);
  const url = state.panelURL;
  const admin = await adminSession(openSession, state, "v113-admin-abort");
  servers.abort = await newServer(admin, state, await importEgg(admin, abortEgg()), {
    name: "e2e-v113-abort",
    autostart: false,
  });
  const id = servers.abort;
  const owner = await ownerSession(openSession, state, "v113-owner-abort");
  await start(owner, url, id);
  expect(await stop(owner, url, id)).toEqual(
    expect.objectContaining({ reason: "stopped", exit_code: 0 }),
  );
  expect(await file(owner, url, id, STOPPED_BY)).toBe("SIGABRT");

  await start(owner, url, id);
  let previous: string | undefined;
  for (const code of [3, 4]) {
    await owner.goto(routes.server(id));
    await consoleReady(owner);
    await typeLine(owner, `exit ${code}`);
    const after = (await waitForCoreServer(
      owner,
      url,
      id,
      `restarted after the crash with exit code ${code}`,
      (s) =>
        s.runtime_state === "running" &&
        s.last_crash?.exit_code === code &&
        s.last_crash.at !== previous,
      90_000,
    )) as ServerView;
    expect(after.last_crash?.decision).toBe("restarted");
    expect(after.crash_locked).toBe(false);
    previous = after.last_crash?.at;
  }
});

test("a server on the operator's network with a mount among its files, stopped with SIGKILL", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(6 * 60_000);
  const url = state.panelURL;
  const admin = await adminSession(openSession, state, "v113-admin-kill");
  await ok(admin, url, "POST", `${nodePath()}/allocations`, 201, {
    ip: NET_IP,
    ports: [String(CUSTOM_PORT)],
    alias: null,
  });
  servers.kill = await newServer(admin, state, killEggId, {
    name: "e2e-v113-kill",
    network_mode: "custom",
    network_name: customNetworkName(state),
    allocations: {
      auto: {
        ip: NET_IP,
        port_start: CUSTOM_PORT,
        port_end: CUSTOM_PORT,
        dedicated_ip: false,
        count: 1,
      },
    },
  });
  const id = servers.kill;
  const mount = await ok<{ id: string }>(admin, url, "POST", "/api/application/mounts", 201, {
    name: "e2e-v113-arenas",
    source_path: mountSource(state),
    target_path: MOUNT_TARGET,
    read_only: true,
    node_ids: [nodeId()],
  });
  const mounts = `/api/application/servers/${id}/mounts`;
  if (canMount(state)) {
    await ok(admin, url, "PUT", mounts, 200, { mount_ids: [mount.id] });
  } else {
    expect(await refused(admin, url, "PUT", mounts, { mount_ids: [mount.id] })).toMatchObject({
      status: 409,
      code: "mount_not_allowed",
    });
  }

  const owner = await ownerSession(openSession, state, "v113-owner-kill");
  await start(owner, url, id);
  expect(await consoleProbe(owner, id, `listen ${CONTAINER_PORT}`, /^listen /)).toBe(
    `listen ok ${CONTAINER_PORT}`,
  );
  await expectBanner(state, NET_IP, CUSTOM_PORT, CONTAINER_PORT);
  if (canMount(state)) {
    expect(await consoleProbe(owner, id, `cat arenas/${MOUNT_FILE}`, /^(?!echo: )/)).toBe(
      await readOnNode(state, `${mountSource(state)}/${MOUNT_FILE}`),
    );
    expect((await mountOf(admin, url, id)).skipped_reason).toBeUndefined();
  }
  expect(await stop(owner, url, id)).toEqual(
    expect.objectContaining({ reason: "stopped", exit_code: 137 }),
  );
  await start(owner, url, id);
});

/** The only mount of the server as the admin sees it. */
async function mountOf(page: Page, url: string, id: string) {
  const { data } = await ok<{
    data: Array<{ target_path: string; enabled: boolean; skipped_reason?: string }>;
  }>(page, url, "GET", `/api/application/servers/${id}/mounts`, 200);
  const found = data.find((m) => m.target_path === MOUNT_TARGET);
  if (found === undefined) throw new Error(`no mount at ${MOUNT_TARGET}`);
  return found;
}

test("a restart of the daemon keeps the servers; after one of the host they start again", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(8 * 60_000);
  const url = state.panelURL;
  const admin = await adminSession(openSession, state, "v113-admin-restart");
  const flags: V113Flags = { customNetwork: customNetworkName(state), dataMountTargets: true };
  await start(admin, url, servers.shell);
  const all = Object.values(servers);
  const before = await Promise.all(all.map(runningContainers));
  expect(
    before.map((c) => c.length),
    "one container each, and a network sandbox",
  ).toEqual([1, 1, 2]);

  await stopDaemon(readState());
  await startWith(admin, url, flags);
  for (const id of all) await waitForRuntime(admin, id, "running", 60_000);
  expect(await Promise.all(all.map(runningContainers)), "the same containers").toEqual(before);
  const settings = await daemonSettings(admin, url);
  expect(settings.effective?.find((r) => r.name === "sftp_listen")).toMatchObject({
    value: state.sftpListen,
    source: "remote",
  });

  await stopDaemon(readState());
  await killContainers(all);
  const undo = await newBootID(state);
  try {
    await startWith(admin, url, { ...flags, dataMountTargets: false });
  } finally {
    await undo();
  }
  await waitForRuntime(admin, servers.shell, "running", 120_000);
  await waitForRuntime(admin, servers.kill, "running", 120_000);
  if (canMount(state)) {
    await expect
      .poll(async () => (await mountOf(admin, url, servers.kill)).skipped_reason, {
        message: "the mount that the operator no longer allows is left out",
        timeout: 60_000,
      })
      .toBe("mount_not_allowed");
  }
  // The servers wait for their place in the row of starts in any order, and the
  // daemon decides about this one when its turn comes.
  const abort = () => clientServer(admin, url, servers.abort);
  await expect
    .poll(async () => ((await abort()) as ServerView).pending_start ?? null, {
      message: "no start is planned without autostart",
      timeout: 60_000,
    })
    .toBeNull();
  expect((await abort()).runtime_state, "no autostart").toBe("offline");
});
