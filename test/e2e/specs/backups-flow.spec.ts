// SPEC-0006 AC-30 E, AC-31/32/35. Real APIs; completion gates are explicit.
import { createHash, randomBytes } from "node:crypto";
import { join } from "node:path";
import type { Locator, Page } from "@playwright/test";
import type { components } from "../../../web/api-client/src/schema.ts";
import {
  admitBackupOperation,
  archiveFiles,
  type Backup,
  BackupOperationFailure,
  backupPath,
  backupProof,
  downloadBackup,
  expectRevokedStream,
  gatewayTarget,
  readyDownload,
  retryBusyOperation,
  waitForBackup,
} from "../harness/backups.ts";
import { asRoot, daemonProblems } from "../harness/daemon.ts";
import {
  confirmPreview,
  createServer,
  importPreview,
  readEggFixture,
  waitForInstallDone,
} from "../harness/eggs.ts";
import { entryNames, filesToken, fsFetch, q, readContent } from "../harness/files.ts";
import { expect, expectNoAxeViolations, login, type Session, test } from "../harness/fixtures.ts";
import { ok, refused, userId } from "../harness/network.ts";
import { type RunState, readState } from "../harness/run-state.ts";

type Kind = "gateway_disk" | "gateway_s3" | "node_local";
const BUSY = "urn:halvo:problem:backup_repository_busy";
const downloadSettings = (rate: number): components["schemas"]["NodeSettingsUpdate"] => ({
  disk_overallocation_percent: null,
  memory_overallocation_percent: null,
  reserved_shared_cores: null,
  memory_reserve_mib: null,
  backup_download_limit_kib: rate,
});

const ORIGINAL = new Map([
  ["world.txt", Buffer.from("halvo backup fixture\n")],
  ["binary.dat", Buffer.from([0, 1, 2, 255])],
]);

async function setup(admin: Session, state: RunState, kind: Kind, suffix: string) {
  const node = readState().nodeId;
  if (node === undefined) throw new Error("M1 did not enroll the node");
  const targets = await ok<components["schemas"]["BackupTargetList"]>(
    admin.page,
    state.panelURL,
    "GET",
    "/api/application/backup-targets",
    200,
  );
  const target =
    targets.data.find((row) => row.kind === kind) ??
    (await ok<components["schemas"]["BackupTarget"]>(
      admin.page,
      state.panelURL,
      "POST",
      "/api/application/backup-targets",
      201,
      kind === "node_local" ? { name: `E2E ${suffix}`, kind } : gatewayTarget(kind),
    ));
  const binding = await admin.page.request.put(`/api/application/nodes/${node}/backup-target`, {
    headers: { Origin: state.panelURL },
    data: { target_id: target.id },
  });
  expect(binding.status()).toBe(200);
  const egg = JSON.parse(readEggFixture("halvo-test-server.egg.json")) as Record<string, unknown>;
  const preview = await importPreview(admin.page, {
    paste: JSON.stringify({ ...egg, name: `E2E backup ${suffix}` }),
  });
  expect(preview.error_count).toBe(0);
  const imported = await confirmPreview(admin.page);
  const body = {
    name: `e2e-backup-${suffix}`,
    node_id: node,
    egg_id: imported.id,
    owner_id: await userId(admin.page, state.panelURL, state.owner.email),
    limits: { memory_mib: 256, cpu_percent: 100, disk_mib: 1024 },
    backup_limit: 10,
  };
  const server = await createServer(admin, state.panelURL, body);
  const installed = await waitForInstallDone(admin.page, server.id, 120_000);
  expect(
    installed.server.provisioning,
    `backup fixture provisioning: ${installed.server.provisioning_error_type ?? "no error"}; ` +
      `daemon log:\n${installed.server.provisioning === "ready" ? "" : daemonProblems(server.id)}`,
  ).toBe("ready");
  expect(["succeeded", "skipped"]).toContain(installed.install.state);
  return { server: server.id, create: body, target };
}

async function write(
  page: Page,
  panelURL: string,
  server: string,
  name: string,
  body: Buffer,
  mode = "create",
) {
  const token = await filesToken(page, panelURL, server, "write");
  const response = await fsFetch(token, `/content?path=${q(name)}&mode=${mode}`, {
    method: "PUT",
    body: new Uint8Array(body),
    headers: { "Content-Type": "application/octet-stream" },
  });
  expect(response.status, `write ${name}`).toBe(mode === "create" ? 201 : 200);
}

async function backup(owner: Session, state: RunState, server: string, name = "E2E file set") {
  let previousId: string | undefined;
  return retryBusyOperation(async (attempt) => {
    if (previousId !== undefined) expect((await backupProof("idle", previousId)).idle).toBe(true);
    const row = await admitted<Backup>(owner, state, "POST", backupPath(server), {
      name: attempt === 0 ? name : `${name} after busy refusal`,
    });
    previousId = row.id;
    const saved = await waitForBackup(owner.page, state.panelURL, server, row.id);
    await backupProof("inspect", saved.id);
    expect((await backupProof("idle", saved.id)).idle).toBe(true);
    return saved;
  });
}

// Backup completion and the daemon's independent lease-ended event may arrive
// in different frames. Retry only the documented busy response, within a bound.
async function admitted<T>(
  owner: Session,
  state: RunState,
  method: "POST" | "DELETE",
  path: string,
  data?: unknown,
): Promise<T> {
  return admitBackupOperation<T>(owner.page, state.panelURL, method, path, data);
}

// The create-from-backup response precedes its restore ID; normal admissions
// already know their ID and must not settle on an earlier history entry.
async function waitRestoreResult(
  page: Page,
  panelURL: string,
  server: string,
  expectedId?: string,
) {
  await expect
    .poll(
      async () => {
        const row = await ok<components["schemas"]["Server"]>(
          page,
          panelURL,
          "GET",
          `/api/client/servers/${server}`,
          200,
        );
        const result = row.restore_result;
        const matches = result != null && (expectedId === undefined || result.id === expectedId);
        if (matches && result.state === "failed") {
          if (
            result.error_type === "urn:halvo:problem:backup_repository_busy" &&
            result.phase_reached != null
          ) {
            throw new Error("restore reported busy after execution began");
          }
          throw new BackupOperationFailure("restore", result.error_type);
        }
        if (row.provisioning === "failed" || row.restore_state === "failed")
          throw new Error("server restore failed");
        return {
          provisioning: row.provisioning,
          active: row.restore_state ?? null,
          result: matches ? result.state : null,
        };
      },
      {
        message: `server ${server} has completed restore ${expectedId ?? "from backup"}`,
        timeout: 180_000,
        intervals: [250, 500, 1000],
      },
    )
    .toEqual({ provisioning: "ready", active: null, result: "succeeded" });
}

async function restore(
  owner: Session,
  state: RunState,
  server: string,
  id: string,
  mode: "merge" | "replace",
) {
  await retryBusyOperation(async () => {
    expect((await backupProof("idle", id)).idle).toBe(true);
    const restored = await admitted<components["schemas"]["Restore"]>(
      owner,
      state,
      "POST",
      `${backupPath(server, id)}/restore`,
      { mode },
    );
    expect(restored.mode).toBe(mode);
    await waitRestoreResult(owner.page, state.panelURL, server, restored.id);
  });
  const token = await filesToken(owner.page, state.panelURL, server, "read");
  for (const [name, body] of ORIGINAL)
    expect((await readContent(token, name)).equals(body), name).toBe(true);
  const names = await entryNames(token, ".");
  if (mode === "replace") expect(names.sort()).toEqual([...ORIGINAL.keys()].sort());
  else expect(names).toContain("after-backup.txt");
}

async function remove(owner: Session, state: RunState, server: string, id: string) {
  await admitted(owner, state, "DELETE", backupPath(server, id));
  await expect
    .poll(async () => (await owner.page.request.get(backupPath(server, id))).status(), {
      message: "known backup deletion confirmed",
      timeout: 120_000,
      intervals: [250, 500, 1000],
    })
    .toBe(404);
}

for (const kind of ["gateway_disk", "gateway_s3", "node_local"] as const) {
  // AC: SPEC-0006 AC-31
  // AC: SPEC-0006 AC-32
  test(`AC-31/32: ${kind} create, ${kind === "gateway_disk" ? "replace" : "merge"}, delete`, async ({
    run: state,
    openSession,
  }) => {
    test.setTimeout(12 * 60_000);
    const admin = await openSession(`backups-${kind}-admin`, { access: "privileged" });
    const owner = await openSession(`backups-${kind}-owner`, { access: "nonPrivileged" });
    await login(admin, state.admin, "admin-password");
    await login(owner, state.owner, "owner-password");
    const { server } = await setup(admin, state, kind, kind);
    for (const [name, bytes] of ORIGINAL)
      await write(owner.page, state.panelURL, server, name, bytes);
    const saved = await backup(owner, state, server);
    expect(saved.target_kind).toBe(kind);
    await write(
      owner.page,
      state.panelURL,
      server,
      "world.txt",
      Buffer.from("changed\n"),
      "replace",
    );
    await write(
      owner.page,
      state.panelURL,
      server,
      "after-backup.txt",
      Buffer.from("merge retains me\n"),
    );
    await restore(owner, state, server, saved.id, kind === "gateway_disk" ? "replace" : "merge");
    await remove(owner, state, server, saved.id);
    if (kind !== "node_local") {
      const proof = await backupProof("inspect", saved.id);
      expect(proof.forgotten).toContain(saved.snapshot_id);
      expect(proof.snapshots).not.toContain(saved.snapshot_id);
    }
  });
}

// AC: SPEC-0006 AC-35
test("AC-35: kept backup becomes orphaned and creates a server on the same node", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(12 * 60_000);
  const admin = await openSession("backups-orphan-admin", { access: "privileged" });
  const owner = await openSession("backups-orphan-owner", { access: "nonPrivileged" });
  await login(admin, state.admin, "admin-password");
  await login(owner, state.owner, "owner-password");
  const fixture = await setup(admin, state, "node_local", "orphan");
  for (const [name, bytes] of ORIGINAL)
    await write(owner.page, state.panelURL, fixture.server, name, bytes);
  const saved = await backup(owner, state, fixture.server);
  await ok(
    admin.page,
    state.panelURL,
    "DELETE",
    `/api/application/servers/${fixture.server}?keep_backups=true`,
    202,
  );
  await expect
    .poll(
      async () =>
        (await admin.page.request.get(`/api/application/servers/${fixture.server}`)).status(),
      {
        timeout: 180_000,
        intervals: [250, 500, 1000],
      },
    )
    .toBe(404);
  const orphans = await ok<components["schemas"]["AdminBackupList"]>(
    admin.page,
    state.panelURL,
    "GET",
    "/api/application/backups?orphaned=true",
    200,
  );
  expect(orphans.data.find((row) => row.id === saved.id)).toMatchObject({
    orphaned: true,
    server_id: null,
    origin_server_id: fixture.server,
  });
  const description = await ok<components["schemas"]["BackupServerDescription"]>(
    admin.page,
    state.panelURL,
    "GET",
    `/api/application/backups/${saved.id}/description`,
    200,
  );
  expect(description.name).toBe(fixture.create.name);
  // AC-35 is the create-from-backup restore itself, never a substitute path.
  // D113: admission waits out a 409 busy within its bound; if an exclusive job
  // still wins before the command build, the automatic restore settles busy
  // without executing. Then only that new, empty server is deleted and the same
  // create-from-backup request is admitted once more after an idle proof.
  const created = await retryBusyOperation(async (attempt) => {
    expect((await backupProof("idle", saved.id)).idle).toBe(true);
    const row = await admitBackupOperation<{ id: string }>(
      admin.page,
      state.panelURL,
      "POST",
      "/api/application/servers",
      {
        egg: "egg_id",
        ...fixture.create,
        name: attempt === 0 ? "e2e-restored-orphan" : "e2e-restored-orphan-after-busy",
        from_backup_id: saved.id,
      },
      201,
    );
    try {
      await waitRestoreResult(owner.page, state.panelURL, row.id);
    } catch (error) {
      if (error instanceof BackupOperationFailure && error.problemType === BUSY) {
        test.info().annotations.push({
          type: "d113-busy",
          description: "create-from-backup restore settled busy before execution; re-created once",
        });
        await ok(admin.page, state.panelURL, "DELETE", `/api/application/servers/${row.id}`, 202);
        await expect
          .poll(
            async () =>
              (await admin.page.request.get(`/api/application/servers/${row.id}`)).status(),
            { timeout: 180_000, intervals: [250, 500, 1000] },
          )
          .toBe(404);
      }
      throw error;
    }
    return row;
  });
  const token = await filesToken(owner.page, state.panelURL, created.id, "read");
  for (const [name, bytes] of ORIGINAL)
    expect((await readContent(token, name)).equals(bytes), name).toBe(true);
  expect((await entryNames(token, ".")).sort()).toEqual([...ORIGINAL.keys()].sort());
});

// AC: SPEC-0006 AC-35
test("AC-35, S-03: subuser download permission is enforced and an active stream is revoked", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(12 * 60_000);
  const admin = await openSession("backups-revoke-admin", { access: "privileged" });
  const owner = await openSession("backups-revoke-owner", { access: "nonPrivileged" });
  const sub = await openSession("backups-revoke-subuser", { access: "nonPrivileged" });
  await login(admin, state.admin, "admin-password");
  await login(owner, state.owner, "owner-password");
  await login(sub, state.subuser, "subuser-password");
  const { server } = await setup(admin, state, "node_local", "revocation");
  // Incompressible data exceeds socket buffers and keeps the paused stream
  // active; the 1 MiB/s limit still permits the first pack within the deadline.
  const payloadBytes = 64 * 1024 * 1024;
  await write(owner.page, state.panelURL, server, "slow.dat", randomBytes(payloadBytes));
  const saved = await backup(owner, state, server);
  const invite = await ok<components["schemas"]["Subuser"]>(
    owner.page,
    state.panelURL,
    "POST",
    `/api/client/servers/${server}/subusers`,
    201,
    {
      email: state.subuser.email,
      permissions: ["server.backups.read"],
    },
  );
  expect(
    await refused(sub.page, state.panelURL, "POST", `${backupPath(server, saved.id)}/download`),
  ).toMatchObject({ status: 403, code: "forbidden" });
  await sub.page.goto(`/servers/${server}/backups`);
  await expectNoDownloadOffered(sub.page, saved.name);
  await ok(
    owner.page,
    state.panelURL,
    "PATCH",
    `/api/client/servers/${server}/subusers/${invite.id}`,
    200,
    { permissions: ["server.backups.read", "server.backups.download"] },
  );
  const node = readState().nodeId;
  expect(node).toBeDefined();
  await ok(
    admin.page,
    state.panelURL,
    "PATCH",
    `/api/application/nodes/${node}`,
    200,
    downloadSettings(1024),
  );
  try {
    const grant = await readyDownload(sub.page, state.panelURL, server, saved.id);
    const response = await downloadBackup(grant, AbortSignal.timeout(30_000));
    expect(response.status).toBe(200);
    await expectRevokedStream(
      response,
      async () => {
        await ok(
          owner.page,
          state.panelURL,
          "PATCH",
          `/api/client/servers/${server}/subusers/${invite.id}`,
          200,
          { permissions: ["server.backups.read"] },
        );
      },
      payloadBytes,
    );
    expect(
      await refused(sub.page, state.panelURL, "POST", `${backupPath(server, saved.id)}/download`),
    ).toMatchObject({ status: 403, code: "forbidden" });
  } finally {
    await ok(
      admin.page,
      state.panelURL,
      "PATCH",
      `/api/application/nodes/${node}`,
      200,
      downloadSettings(0),
    );
  }
});

/**
 * Without the download permission the backup row offers no download: since
 * TASK-0314 Download is an item of the row's "More actions for" menu, which a
 * read-only subuser does not get at all (nothing else in it applies).
 */
async function expectNoDownloadOffered(page: Page, name: string) {
  await expect(page.getByText(name, { exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: /download/i })).toHaveCount(0);
  await expect(page.getByRole("button", { name: `More actions for ${name}`, exact: true })).toHaveCount(0);
}

/**
 * AC-30 E: keyboard opening, focus inside, Tab cycling within the (alert)
 * dialog, Escape and focus return to the trigger; axe on the open dialog.
 */
async function expectKeyboardDialog(
  page: Page,
  trigger: Locator,
  label: string,
  fill?: (dialog: Locator) => Promise<void>,
  menuItem?: string,
) {
  await expect(trigger, `${label} trigger`).toBeEnabled();
  await trigger.focus();
  await page.keyboard.press("Enter");
  if (menuItem !== undefined) {
    // TASK-0290/TASK-0314: backup rows keep their actions in a row menu;
    // the arrow keys reach the item, Enter opens its dialog.
    const item = page.getByRole("menu").getByRole("menuitem", { name: menuItem, exact: true });
    await expect(item, `${label} menu item`).toBeVisible();
    for (let i = 0; i < 10 && !(await item.evaluate((el) => el === document.activeElement)); i++)
      await page.keyboard.press("ArrowDown");
    await expect(item, `${label} menu item takes focus from the arrow keys`).toBeFocused();
    await page.keyboard.press("Enter");
  }
  const dialog = page.getByRole("dialog").or(page.getByRole("alertdialog"));
  await expect(dialog, `${label} opens from the keyboard`).toBeVisible();
  await expectNoAxeViolations(page, `${label} dialog`);
  const focusInside = () =>
    dialog.evaluate((el) => {
      const active = document.activeElement;
      return el.contains(active)
        ? "inside"
        : `outside:${active?.tagName ?? "none"}:${active?.getAttribute("data-slot") ?? ""}`;
    });
  // Base UI's focus guards redirect through a microtask at the boundaries.
  const settle = { timeout: 2_000, intervals: [0, 20, 100] };
  await expect.poll(focusInside, { message: `${label} takes focus`, ...settle }).toBe("inside");
  await fill?.(dialog);
  for (let i = 0; i < 12; i++) {
    await page.keyboard.press("Tab");
    await expect
      .poll(focusInside, { message: `Tab ${i + 1} stays within ${label}`, ...settle })
      .toBe("inside");
  }
  await page.keyboard.press("Escape");
  await expect(dialog, `${label} closes on Escape`).toHaveCount(0);
  await expect(trigger, `${label} returns focus to its trigger`).toBeFocused();
}

const reflows = (page: Page) =>
  page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth);

// AC: SPEC-0006 AC-30
test("AC-30 E: backup pages at 320px, axe, keyboard dialogs and focus return", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(12 * 60_000);
  const admin = await openSession("backups-a11y-admin", { access: "privileged" });
  const owner = await openSession("backups-a11y-owner", { access: "nonPrivileged" });
  await login(admin, state.admin, "admin-password");
  await login(owner, state.owner, "owner-password");
  const { server } = await setup(admin, state, "node_local", "accessibility");
  await owner.page.emulateMedia({ reducedMotion: "reduce" });
  await owner.page.setViewportSize({ width: 320, height: 720 });
  await owner.page.goto(`/servers/${server}/backups`);
  await expectNoAxeViolations(owner.page, "empty backup page at 320px");
  expect(await reflows(owner.page)).toBe(true);
  await expectKeyboardDialog(
    owner.page,
    owner.page.getByRole("button", { name: /create backup/i }),
    "backup creation",
    async (dialog) => {
      await dialog
        .getByRole("textbox", { name: /name/i })
        .fill(
          "Sicherung der außergewöhnlich umfangreichen Minecraft-Spielwelt für Wartungsarbeiten",
        );
    },
  );
  // The row dialogs need one completed backup of this test's own server.
  for (const [file, bytes] of ORIGINAL)
    await write(owner.page, state.panelURL, server, file, bytes);
  // A D113 retry renames the backup; the labels follow the saved name.
  const { name } = await backup(owner, state, server, "E2E keyboard backup");
  await owner.page.goto(`/servers/${server}/backups`);
  await expect(owner.page.getByText(name, { exact: true })).toBeVisible();
  await expectNoAxeViolations(owner.page, "backup page with a backup at 320px");
  expect(await reflows(owner.page), "backup page with a backup reflows at 320px").toBe(true);
  // TASK-0314: the row keeps Restore as its own button; rename/lock and
  // delete moved into the row's "More actions for" menu.
  for (const [label, trigger, menuItem] of [
    ["client restore", `Restore ${name}`, undefined],
    ["client rename or lock", `More actions for ${name}`, "Rename or lock"],
    ["client delete confirmation", `More actions for ${name}`, "Delete"],
  ] as const)
    await expectKeyboardDialog(
      owner.page,
      owner.page.getByRole("button", { name: trigger, exact: true }),
      label,
      undefined,
      menuItem,
    );
  await admin.page.emulateMedia({ reducedMotion: "reduce" });
  await admin.page.setViewportSize({ width: 320, height: 720 });
  const dialogs: Record<string, ReadonlyArray<readonly [string, string, string?]>> = {
    "/admin/backups/targets": [["add target", "Add a target"]],
    // The admin table opens these dialogs from the row's "Actions for" menu
    // (TASK-0290); the focus returns to that menu button.
    [`/admin/backups?server_id=${server}`]: [
      ["admin restore", `Actions for ${name}`, "Restore into a server"],
      ["admin rename or lock", `Actions for ${name}`, "Rename or lock"],
      ["admin delete confirmation", `Actions for ${name}`, "Delete"],
    ],
    // Without injected snapshots or a recovery action these pages open no
    // dialog here; the suspicious delete reuses the ConfirmDialog above.
    "/admin/backups/suspicious": [],
    "/admin/backups/recovery": [],
  };
  for (const [path, triggers] of Object.entries(dialogs)) {
    await admin.page.goto(path);
    if (triggers.length > 0)
      await expect(
        admin.page.getByRole("button", { name: triggers[0]?.[1], exact: true }),
      ).toBeVisible();
    await expectNoAxeViolations(admin.page, path);
    expect(await reflows(admin.page), `${path} reflows at 320px`).toBe(true);
    for (const [label, trigger, menuItem] of triggers)
      await expectKeyboardDialog(
        admin.page,
        admin.page.getByRole("button", { name: trigger, exact: true }),
        label,
        undefined,
        menuItem,
      );
  }
});

// AC: SPEC-0006 AC-31
test("AC-31 download: gzip-tar contents equal the backup", async ({ run: state, openSession }) => {
  const admin = await openSession("backups-download-admin", { access: "privileged" });
  const owner = await openSession("backups-download-owner", { access: "nonPrivileged" });
  await login(admin, state.admin, "admin-password");
  await login(owner, state.owner, "owner-password");
  const { server } = await setup(admin, state, "gateway_disk", "download");
  for (const [name, bytes] of ORIGINAL)
    await write(owner.page, state.panelURL, server, name, bytes);
  const saved = await backup(owner, state, server);
  const grant = await readyDownload(owner.page, state.panelURL, server, saved.id);
  const response = await downloadBackup(grant);
  expect(response.status).toBe(200);
  expect(response.headers.get("cache-control")).toContain("no-store");
  expect(response.headers.get("content-disposition")).toContain(".tar.gz");
  expect(archiveFiles(Buffer.from(await response.arrayBuffer()))).toEqual(ORIGINAL);
});

// AC: SPEC-0006 AC-35
test("AC-35: subuser without download permission sees no action and gets API 403", async ({
  run: state,
  openSession,
}) => {
  const admin = await openSession("backups-permission-admin", { access: "privileged" });
  const owner = await openSession("backups-permission-owner", { access: "nonPrivileged" });
  const sub = await openSession("backups-permission-subuser", { access: "nonPrivileged" });
  await login(admin, state.admin, "admin-password");
  await login(owner, state.owner, "owner-password");
  await login(sub, state.subuser, "subuser-password");
  const { server } = await setup(admin, state, "node_local", "permission");
  for (const [name, bytes] of ORIGINAL)
    await write(owner.page, state.panelURL, server, name, bytes);
  const saved = await backup(owner, state, server);
  await ok(owner.page, state.panelURL, "POST", `/api/client/servers/${server}/subusers`, 201, {
    email: state.subuser.email,
    permissions: ["server.backups.read"],
  });
  expect(
    await refused(sub.page, state.panelURL, "POST", `${backupPath(server, saved.id)}/download`),
  ).toMatchObject({ status: 403, code: "forbidden" });
  await sub.page.goto(`/servers/${server}/backups`);
  await expectNoDownloadOffered(sub.page, saved.name);
});

for (const kind of ["gateway_disk", "gateway_s3"] as const) {
  // AC: SPEC-0006 AC-33
  test(`AC-33: ${kind} refuses node DELETE and retains a backdated snapshot through prune and forget`, async ({
    run: state,
    openSession,
  }) => {
    test.setTimeout(12 * 60_000);
    const admin = await openSession(`backups-protect-${kind}-admin`, { access: "privileged" });
    const owner = await openSession(`backups-protect-${kind}-owner`, { access: "nonPrivileged" });
    await login(admin, state.admin, "admin-password");
    await login(owner, state.owner, "owner-password");
    const { server } = await setup(admin, state, kind, `protect-${kind}`);
    for (const [name, bytes] of ORIGINAL)
      await write(owner.page, state.panelURL, server, name, bytes);
    const saved = await backup(owner, state, server);
    const proof = await backupProof("protect", saved.id);
    // D108/D87: the proxy's layout admits a node DELETE only for locks/<id>;
    // the same credential reads that snapshot, so 403 is the policy refusal.
    expect(proof.read_status).toBe(200);
    expect(proof.delete_status).toBe(403);
    expect(proof.suspicious).toBe(true);
    expect(proof.pruned).toBe(true);
    expect(proof.snapshots).toEqual(
      expect.arrayContaining([saved.snapshot_id, proof.injected_snapshot]),
    );
    const suspicious = await ok<components["schemas"]["SuspiciousSnapshotList"]>(
      admin.page,
      state.panelURL,
      "GET",
      "/api/application/backups/suspicious",
      200,
    );
    expect(
      suspicious.data.some(
        (row) =>
          row.snapshot_id === proof.injected_snapshot && row.repository_id === proof.repository_id,
      ),
    ).toBe(true);
    await remove(owner, state, server, saved.id);
    const after = await backupProof("inspect", saved.id);
    expect(after.forgotten).toContain(saved.snapshot_id);
    expect(after.forgotten).not.toContain(proof.injected_snapshot);
    expect(after.snapshots).toContain(proof.injected_snapshot);
    expect(after.snapshots).not.toContain(saved.snapshot_id);
  });
}

test("D112: restore skips an absolute symlink, reaches done and displays its status warning", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(12 * 60_000);
  const admin = await openSession("backups-symlink-admin", { access: "privileged" });
  const owner = await openSession("backups-symlink-owner", { access: "nonPrivileged" });
  await login(admin, state.admin, "admin-password");
  await login(owner, state.owner, "owner-password");
  const { server } = await setup(admin, state, "node_local", "absolute-link");
  for (const [name, bytes] of ORIGINAL)
    await write(owner.page, state.panelURL, server, name, bytes);
  await asRoot(
    state.node,
    "ln",
    ["-s", "--", "/etc/passwd", join(state.daemonDirs.servers, server, "data", "absolute-link")],
    "backup-fixture.log",
  );
  const saved = await backup(owner, state, server);
  await write(owner.page, state.panelURL, server, "world.txt", Buffer.from("changed\n"), "replace");
  await restore(owner, state, server, saved.id, "replace");
  const result = await ok<components["schemas"]["Server"]>(
    owner.page,
    state.panelURL,
    "GET",
    `/api/client/servers/${server}`,
    200,
  );
  expect(result.restore_state ?? null).toBeNull();
  expect(result.restore_result).toMatchObject({
    state: "succeeded",
    phase_reached: "done",
    skipped_absolute_symlinks: 1,
    skipped_sample: ["absolute-link"],
  });
  await owner.page.goto(`/servers/${server}/backups`);
  const warning = owner.page
    .getByRole("status")
    .filter({ hasText: "Absolute symbolic links were not restored" });
  await expect(warning).toBeVisible();
  await expect(warning).toContainText("absolute-link");
  await expectNoAxeViolations(owner.page, "successful restore with skip warning");
});

// Last: this intentionally drops this run's panel database. No product/API
// access follows; artifact collection and root/process cleanup need no DB.
// AC: SPEC-0006 AC-34
test("AC-34: recovery words and sidecar restore the file set after dropping the panel database", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(12 * 60_000);
  const admin = await openSession("backups-offline-admin", { access: "privileged" });
  const owner = await openSession("backups-offline-owner", { access: "nonPrivileged" });
  await login(admin, state.admin, "admin-password");
  await login(owner, state.owner, "owner-password");
  const { server } = await setup(admin, state, "gateway_disk", "offline");
  for (const [name, bytes] of ORIGINAL)
    await write(owner.page, state.panelURL, server, name, bytes);
  const saved = await backup(owner, state, server);
  const proof = await backupProof("offline", saved.id);
  expect(proof.database_absent).toBe(true);
  expect(proof.files).toEqual(
    Object.fromEntries(
      [...ORIGINAL].map(([name, bytes]) => [
        name,
        createHash("sha256").update(bytes).digest("hex"),
      ]),
    ),
  );
});
