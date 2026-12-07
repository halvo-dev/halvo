// SPEC-0013 AC-07 (TASK-0126, D12, D13, D30(6), D34; T-E01): the egg
// feature flows and a notification end to end on the shipped panel, the root
// daemon and `halvo/test-server:m1`, in the deterministic suite.
//
// - Setup: the admin imports the features egg (harness/features.ts: the
//   native egg with `eula` and `java_version`, the test image under the
//   labels "Java 17" and "Java 21") and creates a running server of the owner
//   on "Java 17"; the owner invites the subuser with console read only.
// - EULA: the owner types the pattern line into the console; the notice
//   appears for the owner and for the subuser's console. The subuser's dialog
//   offers no action and explains whom to ask (T-E01: the console line acts
//   for nobody). Until the owner accepts, eula.txt does not exist; the
//   owner's dialog writes eula=true through the File API and restarts the
//   server; it runs again and eula.txt holds eula=true.
// - Java version: the pattern line → the notice → the dialog switches the
//   image label to "Java 21" through PATCH …/startup and restarts.
// - Notification (D13): a `.halvoignore` with an invalid pattern makes the
//   owner's next backup fail (backup_ignore_invalid, SPEC-0006 D22); the
//   owner gets exactly one backup_failed notification with the server's name
//   and the relative link to its backups, sees it in the notification center,
//   and following it opens the backups page and marks it read.

import {
  confirmPreview,
  createServer,
  importPreview,
  type ServerCreate,
  waitForInstallDone,
  waitForRuntime,
} from "../harness/eggs.ts";
import {
  admitBackupOperation,
  type Backup,
  backupPath,
} from "../harness/backups.ts";
import {
  FEATURE_LINES,
  featuresTestEgg,
  INVALID_IGNORE,
  listNotifications,
  NEW_JAVA,
  OLD_JAVA,
} from "../harness/features.ts";
import { filesToken, fsFetch, q } from "../harness/files.ts";
import {
  expect,
  expectNoAxeViolations,
  login,
  type Session,
  test,
} from "../harness/fixtures.ts";
import {
  clientServer,
  type CoreServer,
  ok,
  type Subuser,
  userId,
  waitForCoreServer,
} from "../harness/network.ts";
import { readState } from "../harness/run-state.ts";
import { consoleProbe } from "../harness/scheddb.ts";
import {
  consoleInput,
  consoleReady,
  featureUi,
  notificationUi,
  routes,
} from "../harness/ui.ts";

test.describe.configure({ mode: "serial" });
// TASK-0264: the sweep after it (harness/cleanup.ts) deletes e2e-features and
// keeps the network flow's server for core-network-restart.
test.use({ keepServers: ["e2e-core-network"] });

const EGG_NAME = "Halvo SPEC-0013 features server";
const SERVER_NAME = "e2e-features";
const LIMITS = { memory_mib: 256, cpu_percent: 100, disk_mib: 1024 };
const CAT_ANSWER = /^(eula=|cat failed: )/;

let serverId = "";

function nodeId(): string {
  const id = readState().nodeId;
  if (id === undefined) throw new Error("no node in the run state: the M1 flow did not enroll one");
  return id;
}

async function ownerSession(
  openSession: (name: string, opts: { access: "nonPrivileged" }) => Promise<Session>,
  name: string,
): Promise<Session> {
  const state = readState();
  const owner = await openSession(name, { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");
  return owner;
}

/** Types one console line on the server page (needs server.console.command). */
async function typeLine(page: Session["page"], line: string): Promise<void> {
  const input = consoleInput(page);
  await input.fill(line);
  await input.press("Enter");
}

/**
 * Waits for the restart a dialog started: the server's last command is a
 * new, succeeded restart (or start) and the server runs again.
 */
async function waitForRestart(
  page: Session["page"],
  panelURL: string,
  before: string | undefined,
): Promise<CoreServer> {
  return waitForCoreServer(
    page,
    panelURL,
    serverId,
    "the dialog's restart finished and the server runs",
    (s) =>
      s.last_command !== null &&
      s.last_command !== undefined &&
      s.last_command.id !== before &&
      ["restart", "start"].includes(s.last_command.action) &&
      s.last_command.status === "succeeded" &&
      s.runtime_state === "running",
    120_000,
  );
}

// AC: SPEC-0013 AC-07
test("AC-07 setup: a running server of the features egg, a subuser with console read", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(8 * 60_000);
  const url = state.panelURL;
  const admin = await openSession("features-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const preview = await importPreview(admin.page, {
    paste: JSON.stringify(featuresTestEgg(EGG_NAME), null, 2),
  });
  expect(preview.error_count, JSON.stringify(preview.issues)).toBe(0);
  const egg = await confirmPreview(admin.page);
  const body: ServerCreate & { backup_limit: number } = {
    name: SERVER_NAME,
    node_id: nodeId(),
    egg_id: egg.id,
    owner_id: await userId(admin.page, url, state.owner.email),
    limits: LIMITS,
    image_label: OLD_JAVA,
    // SPEC-0006: 0 by default; the notification test makes one backup.
    backup_limit: 2,
  };
  serverId = (await createServer(admin, url, body)).id;
  await waitForInstallDone(admin.page, serverId, 120_000);

  const owner = await ownerSession(openSession, "features-owner-setup");
  const startup = await ok<{ image_label: string | null }>(
    owner.page,
    url,
    "GET",
    `/api/client/servers/${serverId}/startup`,
    200,
  );
  expect(startup.image_label).toBe(OLD_JAVA);
  await ok(owner.page, url, "POST", `/api/client/servers/${serverId}/power`, 202, {
    action: "start",
  });
  await waitForRuntime(owner.page, serverId, "running", 120_000);
  // T-E01: a viewer who may read the console but change nothing.
  await ok<Subuser>(owner.page, url, "POST", `/api/client/servers/${serverId}/subusers`, 201, {
    email: state.subuser.email,
    permissions: ["server.console.read"],
  });
});

// AC: SPEC-0013 AC-07
test("AC-07, T-E01: the EULA flow: notice → dialog → eula.txt → running", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(6 * 60_000);
  const url = state.panelURL;
  expect(serverId, "the setup test created the server").not.toBe("");
  const owner = await ownerSession(openSession, "features-owner-eula");
  const subuser = await openSession("features-subuser-eula", { access: "nonPrivileged" });
  await login(subuser, state.subuser, "subuser-password");
  const ui = featureUi(owner.page);
  const subUi = featureUi(subuser.page);

  await owner.page.goto(routes.server(serverId));
  await consoleReady(owner.page);
  await subuser.page.goto(routes.server(serverId));
  await expect(subuser.page.getByText(SERVER_NAME).first()).toBeVisible();
  expect(await ui.notice("eula").count(), "no notice before the pattern line").toBe(0);

  await typeLine(owner.page, FEATURE_LINES.eula);
  await expect(ui.notice("eula")).toBeVisible({ timeout: 30_000 });
  await expect(ui.notice("eula")).toContainText(ui.eulaTitle);
  // The subuser's console gets the same event (D11: to every console client).
  await expect(subUi.notice("eula")).toBeVisible({ timeout: 30_000 });

  await test.step("T-E01: the line acts for nobody; a console reader cannot accept", async () => {
    expect(
      await consoleProbe(owner.page, serverId, "cat eula.txt", CAT_ANSWER),
      "eula.txt before any click",
    ).toMatch(/^cat failed: /);
    await subUi.review("eula").click();
    const dialog = subUi.dialog("eula");
    await expect(dialog).toBeVisible();
    await expect(dialog).toContainText(subUi.eulaAskOwner);
    await expect(dialog.getByRole("button", { name: subUi.acceptEula })).toHaveCount(0);
    await expectNoAxeViolations(subuser.page, "the EULA dialog without permissions");
    await subuser.page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
  });

  // D34: a console opened later gets the detected set right after the backlog.
  await owner.page.reload();
  await consoleReady(owner.page);
  await expect(ui.notice("eula")).toBeVisible({ timeout: 30_000 });

  const before = (await clientServer(owner.page, url, serverId)).last_command?.id;
  await ui.review("eula").click();
  const dialog = ui.dialog("eula");
  await expect(dialog).toBeVisible();
  await expect(dialog.getByRole("link", { name: /read the minecraft eula/i })).toHaveAttribute(
    "href",
    "https://aka.ms/MinecraftEULA",
  );
  await expectNoAxeViolations(owner.page, "the EULA dialog");
  await dialog.getByRole("button", { name: ui.acceptEula }).click();
  await expect(ui.outcome("eula")).toHaveText(ui.eulaRestarting, { timeout: 60_000 });
  await expect(ui.notice("eula")).toHaveCount(0);

  await waitForRestart(owner.page, url, before);
  expect(await consoleProbe(owner.page, serverId, "cat eula.txt", CAT_ANSWER)).toBe("eula=true");
  // D34: the new start cleared the detected set; a fresh console gets no notice.
  await expectNoNoticeOnFreshConsole(owner.page, "eula");
});

/**
 * Opens the console afresh and requires no notice of `feature`: a marker
 * line's echo arrives after the backlog and anything D34 sends with it.
 */
async function expectNoNoticeOnFreshConsole(page: Session["page"], feature: string) {
  await page.goto(routes.server(serverId));
  await consoleReady(page);
  const marker = `features-marker-${Date.now().toString(36)}`;
  await typeLine(page, marker);
  await expect(page.getByText(`echo: ${marker}`).first()).toBeVisible({ timeout: 30_000 });
  await expect(featureUi(page).notice(feature)).toHaveCount(0);
}

// AC: SPEC-0013 AC-07
test("AC-07: the Java-version flow: notice → image switch → restart", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(6 * 60_000);
  const url = state.panelURL;
  expect(serverId, "the setup test created the server").not.toBe("");
  const owner = await ownerSession(openSession, "features-owner-java");
  const ui = featureUi(owner.page);
  await owner.page.goto(routes.server(serverId));
  await consoleReady(owner.page);

  await typeLine(owner.page, FEATURE_LINES.java_version);
  await expect(ui.notice("java_version")).toBeVisible({ timeout: 30_000 });
  await expect(ui.notice("java_version")).toContainText(ui.javaTitle);

  const before = (await clientServer(owner.page, url, serverId)).last_command?.id;
  await ui.review("java_version").click();
  const dialog = ui.dialog("java_version");
  await expect(dialog).toBeVisible();
  await expect(ui.imageRadio(OLD_JAVA)).toBeChecked();
  await expectNoAxeViolations(owner.page, "the Java-version dialog");
  await ui.imageRadio(NEW_JAVA).check();
  await dialog.getByRole("button", { name: ui.switchImage }).click();
  await expect(ui.outcome("java_version")).toHaveText(ui.imageRestarting, { timeout: 60_000 });

  await waitForRestart(owner.page, url, before);
  const startup = await ok<{ image_label: string | null }>(
    owner.page,
    url,
    "GET",
    `/api/client/servers/${serverId}/startup`,
    200,
  );
  expect(startup.image_label).toBe(NEW_JAVA);
  await expectNoNoticeOnFreshConsole(owner.page, "java_version");
});

// AC: SPEC-0013 AC-07
test("AC-07 (D13): a failed backup notifies the owner in the notification center", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(6 * 60_000);
  const url = state.panelURL;
  expect(serverId, "the setup test created the server").not.toBe("");
  const admin = await openSession("features-admin-backup", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const owner = await ownerSession(openSession, "features-owner-backup");

  const targets = await ok<{ data: Array<{ id: string; kind: string }> }>(
    admin.page,
    url,
    "GET",
    "/api/application/backup-targets",
    200,
  );
  const target =
    targets.data.find((t) => t.kind === "node_local") ??
    (await ok<{ id: string }>(admin.page, url, "POST", "/api/application/backup-targets", 201, {
      name: "E2E SPEC-0013 notifications",
      kind: "node_local",
    }));
  const bound = await admin.page.request.put(`/api/application/nodes/${nodeId()}/backup-target`, {
    headers: { Origin: url },
    data: { target_id: target.id },
  });
  expect(bound.status(), "bind the node-local target").toBe(200);

  const write = await filesToken(owner.page, url, serverId, "write");
  const put = await fsFetch(write, `/content?path=${q(".halvoignore")}&mode=create`, {
    method: "PUT",
    body: new TextEncoder().encode(INVALID_IGNORE),
    headers: { "Content-Type": "application/octet-stream" },
  });
  expect(put.status, "write .halvoignore").toBe(201);
  const earlier = (await listNotifications(owner.page, url)).data.filter(
    (n) => n.kind === "backup_failed",
  );

  const row = await admitBackupOperation<Backup>(owner.page, url, "POST", backupPath(serverId), {
    name: "E2E SPEC-0013 failing",
  });
  let failed: Backup | undefined;
  await expect
    .poll(
      async () => {
        failed = await ok<Backup>(owner.page, url, "GET", backupPath(serverId, row.id), 200);
        return failed.state;
      },
      { message: "the backup fails", timeout: 180_000, intervals: [250, 500, 1000] },
    )
    .toBe("failed");
  expect(failed?.error_type).toBe("urn:halvo:problem:backup_ignore_invalid");

  // D13, D30(3): one notification, catalog params, a relative link, unread.
  let fresh: Awaited<ReturnType<typeof listNotifications>>["data"] = [];
  await expect
    .poll(
      async () => {
        fresh = (await listNotifications(owner.page, url)).data.filter(
          (n) => n.kind === "backup_failed" && !earlier.some((e) => e.id === n.id),
        );
        return fresh.length;
      },
      { message: "the backup_failed notification", timeout: 30_000 },
    )
    .toBe(1);
  const [n] = fresh;
  expect(n?.params).toMatchObject({
    server_name: SERVER_NAME,
    backup_name: "E2E SPEC-0013 failing",
    error_type: "urn:halvo:problem:backup_ignore_invalid",
  });
  expect(n?.link).toBe(`/servers/${serverId}/backups`);
  expect(n?.read_at).toBeNull();

  const nui = notificationUi(owner.page);
  await owner.page.goto(routes.servers);
  await expect(nui.bell).toBeVisible();
  await expect(nui.bell).not.toHaveAttribute("data-unread", "0");
  await nui.bell.click();
  const item = nui.center.locator(`li[data-notification="${n?.id}"]`);
  await expect(item).toBeVisible();
  await expect(item).toContainText(nui.backupFailedText(SERVER_NAME));
  await expectNoAxeViolations(owner.page, "the notification center");
  await item.getByRole("button").click();
  await expect(owner.page).toHaveURL(new RegExp(`/servers/${serverId}/backups$`));
  await expect
    .poll(
      async () =>
        (await listNotifications(owner.page, url)).data.find((x) => x.id === n?.id)?.read_at ??
        null,
      { message: "following the notification marks it read", timeout: 15_000 },
    )
    .not.toBeNull();

  // Review F7: still exactly one after the UI steps (no late duplicate).
  expect(
    (await listNotifications(owner.page, url)).data.filter(
      (x) => x.kind === "backup_failed" && !earlier.some((e) => e.id === x.id),
    ),
    "exactly one backup_failed notification at the end",
  ).toHaveLength(1);

  // Later backups of this server are not this flow's: remove the bad ignore file.
  // A fresh token: the first one may have expired while the backup ran.
  const cleanup = await filesToken(owner.page, url, serverId, "write");
  const del = await fsFetch(cleanup, "/deletions", {
    method: "POST",
    body: JSON.stringify({ paths: [".halvoignore"] }),
    headers: { "Content-Type": "application/json" },
  });
  expect(del.status, "delete .halvoignore").toBe(200);
});
