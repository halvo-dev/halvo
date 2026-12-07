// SPEC-0004 AC-54 (TASK-0036): resource updates, unlimited disk and node
// overallocation end to end, real panel, root daemon, Docker and PostgreSQL.
//
// - An admin raises CPU and memory of a running server in the resource
//   dialog → applied live, no restart required (D41, § 17 effects table).
// - A JVM settings change → "Restart required" until a restart; then the
//   effective command line shows the new settings. The test uses mode `off`
//   with an extra flag: at 1024 MiB on Java 21 the only profile the planner
//   accepts (g1-aikar) is also what `auto` picks, so a forced profile would
//   not change the command line (D82: g1-aikar-large needs 12 288 MiB heap,
//   zgc 4 processors).
// - A disk shrink below usage → `disk_usage_above_limit`, the old limit stays.
// - An unlimited-disk server shows the badge (D40).
// - Node memory overallocation 50 % lets a create pass that 0 % refused (D42).
//
// Runs last in the resources projects: the overallocation step leaves
// never-started servers allocated (there is no server delete in v1 yet).
// Pending until TASK-0031, TASK-0032 and TASK-0033 merge (harness/pending.ts).

import {
  confirmPreview,
  createServer,
  importPreview,
  power,
  waitForInstallDone,
  waitForRuntime,
} from "../harness/eggs.ts";
import { filesToken, fsFetch } from "../harness/files.ts";
import { expect, expectNoAxeViolations, login, type Session, test } from "../harness/fixtures.ts";
import {
  adminNode,
  CONSOLE_RESULT_MS,
  clientServer,
  eggIdByName,
  jvmTestEgg,
  patchNodeSettings,
  type ResourceServer,
  waitForServer,
} from "../harness/resources.ts";
import {
  choose,
  consoleInput,
  consoleOutput,
  consoleReady,
  openDiagnostics,
  resources,
  routes,
} from "../harness/ui.ts";

test.describe.configure({ mode: "serial" });

const NATIVE_EGG_NAME = "Halvo test server";
const JVM_EGG_NAME = "Halvo JVM test server (updates)";
const EXTRA_FLAG = "-Dhalvo.e2e.update=off";

const settled = (s: ResourceServer) =>
  s.pending_resource_update === null ||
  s.pending_resource_update === undefined ||
  s.pending_resource_update.state === "failed";

async function adminSession(
  openSession: (name: string) => Promise<Session>,
  state: { admin: { username: string; email: string } },
  name: string,
): Promise<Session> {
  const admin = await openSession(name, { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  return admin;
}

async function startAndWait(session: Session, panelURL: string, id: string): Promise<void> {
  expect((await power(session.page, panelURL, id, "start")).status).toBe(202);
  await waitForRuntime(session.page, id, "running", 60_000);
}

async function stopAndWait(session: Session, panelURL: string, id: string): Promise<void> {
  expect((await power(session.page, panelURL, id, "stop")).status).toBe(202);
  await waitForRuntime(session.page, id, "offline", 90_000);
}

/** Opens the resource dialog on the admin server page. */
async function openDialog(session: Session, id: string) {
  const { page } = session;
  await page.goto(routes.adminServer(id, "startup"));
  const ui = resources(page);
  await expect(ui.edit).toBeEnabled({ timeout: 30_000 });
  await ui.edit.click();
  await expect(ui.dialog).toBeVisible();
  return ui;
}

// AC: SPEC-0004 AC-54
test("AC-54: CPU and memory raised in the dialog apply live; a disk shrink below usage keeps the old limit", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(10 * 60_000);
  const admin = await adminSession(openSession, state, "resources-update");
  const { page } = admin;
  const eggId = await eggIdByName(page, NATIVE_EGG_NAME);
  const { id } = await createServer(admin, state.panelURL, {
    name: "e2e-res-update",
    node_id: state.nodeId ?? "",
    egg_id: eggId,
    limits: { memory_mib: 256, cpu_percent: 100, disk_mib: 1024 },
  });
  await waitForInstallDone(page, id, 120_000);
  await startAndWait(admin, state.panelURL, id);

  await test.step("raise memory and CPU of the running server: applied live", async () => {
    const ui = await openDialog(admin, id);
    await ui.dialogField.memory.fill("384");
    await ui.dialogField.cpu.fill("200");
    await expectNoAxeViolations(page, "resource dialog (edited)");
    const patched = page.waitForResponse(
      (r) => r.request().method() === "PATCH" && r.url().endsWith(`/servers/${id}/resources`),
    );
    await ui.apply.click();
    expect((await patched).status(), "resource update accepted").toBe(202);
    const after = await waitForServer(page, id, "update settled", settled, 60_000);
    expect(after.pending_resource_update ?? null).toBeNull();
    expect(after.limits).toMatchObject({ memory_mib: 384, cpu_percent: 200 });
    expect(after.applied_resources).toMatchObject({ memory_mib: 384, cpu_percent: 200 });
    expect(after.restart_required ?? false, "memory up and CPU are live changes").toBe(false);
    expect(after.runtime_state).toBe("running");
    await page.goto(routes.server(id));
    await expect(resources(page).restartRequired).toHaveCount(0);
  });

  await test.step("shrink the disk below its usage: disk_usage_above_limit, the old limit stays", async () => {
    await consoleReady(page);
    const input = consoleInput(page);
    await input.focus();
    await page.keyboard.type("write usage.bin 300");
    await page.keyboard.press("Enter");
    await expect(consoleOutput(page, "write ok")).toBeVisible({ timeout: CONSOLE_RESULT_MS });
    await waitForServer(
      page,
      id,
      "usage above 256 MiB reported",
      (s) => (s.resources?.disk_used_bytes ?? 0) > 256 * 1024 * 1024,
      90_000,
    );
    const ui = await openDialog(admin, id);
    await ui.dialogField.disk.fill("256");
    await ui.apply.click();
    const failed = await waitForServer(
      page,
      id,
      "shrink refused",
      (s) => s.pending_resource_update?.state === "failed",
      60_000,
    );
    expect(failed.pending_resource_update?.error_type).toBe(
      "urn:halvo:problem:disk_usage_above_limit",
    );
    expect(failed.limits.disk_mib).toBe(1024);
    await page.goto(routes.server(id));
    await openDiagnostics(page);
    await expect(resources(page).failedChange).toBeVisible();
    await consoleReady(page);
    await expectNoAxeViolations(page, "server page (failed resource change)");
    const write = await filesToken(page, state.panelURL, id, "write");
    await fsFetch(write, "/deletions", {
      method: "POST",
      body: JSON.stringify({ paths: ["usage.bin"] }),
      headers: { "Content-Type": "application/json" },
    });
    await stopAndWait(admin, state.panelURL, id);
  });
});

// AC: SPEC-0004 AC-54
test("AC-54: a JVM settings change needs a restart; then the effective command line shows it", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(10 * 60_000);
  const admin = await adminSession(openSession, state, "resources-update-jvm");
  const { page } = admin;
  const preview = await importPreview(page, {
    paste: JSON.stringify(jvmTestEgg(JVM_EGG_NAME), null, 2),
  });
  expect(preview.error_count).toBe(0);
  const eggId = (await confirmPreview(page)).id;
  const { id } = await createServer(admin, state.panelURL, {
    name: "e2e-res-update-jvm",
    node_id: state.nodeId ?? "",
    egg_id: eggId,
    limits: { memory_mib: 1024, cpu_percent: 100, disk_mib: 1024 },
  });
  await waitForInstallDone(page, id, 120_000);
  await startAndWait(admin, state.panelURL, id);
  const before = await waitForServer(
    page,
    id,
    "effective startup",
    (s) => s.effective_startup?.jvm !== null && s.effective_startup?.jvm !== undefined,
    60_000,
  );
  expect(before.effective_startup?.jvm?.profile).not.toBeNull();

  const ui = await openDialog(admin, id);
  await choose(ui.dialogField.jvmMode, /^off/i);
  await ui.dialogField.extraFlags.fill(EXTRA_FLAG);
  await ui.apply.click();
  const pending = await waitForServer(
    page,
    id,
    "restart required",
    (s) => s.restart_required === true,
    60_000,
  );
  expect(pending.restart_required_fields).toContain("jvm");
  await page.goto(routes.server(id));
  await openDiagnostics(page);
  await expect(resources(page).restartRequired).toBeVisible();
  await consoleReady(page);
  await expectNoAxeViolations(page, "server page (restart required)");

  await stopAndWait(admin, state.panelURL, id);
  await startAndWait(admin, state.panelURL, id);
  const after = await waitForServer(
    page,
    id,
    "new effective startup",
    (s) => s.restart_required === false && (s.effective_startup?.argv ?? []).includes(EXTRA_FLAG),
    60_000,
  );
  expect(after.effective_startup?.jvm?.profile ?? null, "mode off: no profile").toBeNull();
  expect(after.effective_startup?.argv.some((a) => a.startsWith("-Xmx"))).toBe(false);
  await page.reload();
  await openDiagnostics(page);
  await expect(resources(page).restartRequired).toHaveCount(0);
  await expect(page.getByText(EXTRA_FLAG).first()).toBeVisible();
  await stopAndWait(admin, state.panelURL, id);
});

// AC: SPEC-0004 AC-54
test("AC-54: an unlimited-disk server shows the badge", async ({ run: state, openSession }) => {
  const admin = await adminSession(openSession, state, "resources-update-unlimited");
  const { page } = admin;
  const eggId = await eggIdByName(page, NATIVE_EGG_NAME);
  const { id } = await createServer(admin, state.panelURL, {
    name: "e2e-res-unlimited",
    node_id: state.nodeId ?? "",
    egg_id: eggId,
    // Never started; the smallest memory keeps the node's budget for later steps.
    limits: {
      memory_mib: 128,
      cpu_percent: 100,
      disk_mib: 256,
      unlimited: { disk: true, cpu: false },
    },
  });
  expect((await clientServer(page, id)).limits.unlimited).toEqual({ disk: true, cpu: false });
  await page.goto(routes.server(id));
  await openDiagnostics(page);
  await expect(resources(page).unlimitedDisk).toBeVisible();
  await expectNoAxeViolations(page, "server page (unlimited disk)");
});

// AC: SPEC-0004 AC-54
test("AC-54: node memory overallocation 50 % admits a create that 0 % refused", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(5 * 60_000);
  const admin = await adminSession(openSession, state, "resources-update-overalloc");
  const { page } = admin;
  const nodeId = state.nodeId ?? "";
  expect(
    (await patchNodeSettings(page, state.panelURL, nodeId, { memory_overallocation_percent: 0 }))
      .status,
  ).toBe(200);
  const node = await adminNode(page, nodeId);
  const allocation = node.allocation;
  if (allocation?.memory_allowed_mib === null || allocation?.memory_allowed_mib === undefined) {
    throw new Error("the node reports no memory: Node.allocation.memory_allowed_mib is null");
  }
  // One MiB more than the node allows at 0 %, within the 50 % headroom.
  const memory = allocation.memory_allowed_mib - allocation.memory_allocated_mib + 1;
  expect(memory, "the test needs a fitting memory_mib (128–65536)").toBeGreaterThanOrEqual(128);
  expect(memory).toBeLessThanOrEqual(65_536);
  const eggId = await eggIdByName(page, NATIVE_EGG_NAME);
  const body = {
    name: "e2e-res-overalloc",
    node_id: nodeId,
    egg: "egg_id",
    egg_id: eggId,
    limits: { memory_mib: memory, cpu_percent: 100, disk_mib: 256 },
  };
  const refused = await page.request.post("/api/application/servers", {
    headers: { Origin: state.panelURL },
    data: body,
  });
  expect(refused.status(), "create at 0 % overallocation").toBe(409);
  expect(((await refused.json()) as { code?: string }).code).toBe("node_capacity_exceeded");

  await page.goto(routes.node(nodeId, "settings"));
  const settings = resources(page).nodeSettings;
  await settings.memoryOverallocation.fill("50");
  await expectNoAxeViolations(page, "node settings (edited)");
  await settings.save.click();
  await expect(resources(page).settingsSaved).toBeVisible();
  expect((await adminNode(page, nodeId)).settings?.memory_overallocation_percent).toBe(50);

  const admitted = await page.request.post("/api/application/servers", {
    headers: { Origin: state.panelURL },
    data: body,
  });
  expect(admitted.status(), "create at 50 % overallocation").toBe(201);
  // The never-started server keeps its allocation; reset the setting.
  expect(
    (await patchNodeSettings(page, state.panelURL, nodeId, { memory_overallocation_percent: 0 }))
      .status,
  ).toBe(200);
  await expect
    .poll(async () => (await adminNode(page, nodeId)).allocation?.over_allowed)
    .toBe(true);
});
