// SPEC-0004 AC-37, E part (TASK-0036): axe-core, 320 CSS px reflow and the
// keyboard path of the resource edit dialog on the pages TASK-0034 changed,
// against the real panel and daemon of the run (no mocks).
//
// Runs on every data filesystem tier after the M3 flow, on the node the M1
// flow enrolled, with the native test-server egg it imported. Until the
// SPEC-0004 daemon and panel (TASK-0032, TASK-0033) merge, the node reports
// no SPEC-0004 facts and the pages show their "unknown until the daemon
// connects" states; the same checks then cover the filled pages.

import { createServer, power, waitForInstallDone, waitForRuntime } from "../harness/eggs.ts";
import { expect, expectNoAxeViolations, login, test } from "../harness/fixtures.ts";
import {
  adminNode,
  dedicatableCores,
  eggIdByName,
  patchNodeSettings,
} from "../harness/resources.ts";
import {
  choose,
  consoleReady,
  expectReflowAt320,
  openDiagnostics,
  openNodeDetails,
  power as powerButtons,
  resources,
  routes,
  serverForm,
  serverState,
} from "../harness/ui.ts";

test.describe.configure({ mode: "serial" });

const NATIVE_EGG_NAME = "Halvo test server";
const NODE_NAME = "e2e-node";
const SERVER = "e2e-res-pages";

// AC: SPEC-0004 AC-37
test("AC-37 (E): node page, server page, create form and resource dialog pass axe and reflow", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(10 * 60_000);
  const nodeId = state.nodeId;
  if (nodeId === undefined) {
    throw new Error("nodeId is missing: the M1 flow did not enroll the node");
  }
  const admin = await openSession("resources-pages", { access: "privileged" });
  const { page } = admin;
  await login(admin, state.admin, "admin-password");
  const eggId = await eggIdByName(page, NATIVE_EGG_NAME);
  const { id } = await createServer(admin, state.panelURL, {
    name: SERVER,
    node_id: nodeId,
    egg_id: eggId,
    limits: { memory_mib: 128, cpu_percent: 100, disk_mib: 1024 },
  });
  await waitForInstallDone(page, id, 120_000);

  await test.step("node page", async () => {
    await page.goto(routes.node(nodeId));
    await expect(page.getByRole("heading", { name: NODE_NAME }).first()).toBeVisible();
    await openNodeDetails(page);
    await expect(resources(page).diskQuotasFact).toBeVisible();
    await expectNoAxeViolations(page, "node page");
    await expectReflowAt320(page, "node page");
  });

  await test.step("server page, offline and running", async () => {
    await page.goto(routes.server(id));
    await openDiagnostics(page);
    await expect(resources(page).resourcesSection).toBeVisible();
    // The console connects after the page renders; its "Send" button then
    // fades from disabled to enabled. Scan the page as it settles.
    await consoleReady(page);
    await expectNoAxeViolations(page, "server page (offline)");
    await expectReflowAt320(page, "server page (offline)");
    await powerButtons(page).start.click();
    await expect(serverState(page, "running")).toBeVisible({ timeout: 60_000 });
    await consoleReady(page);
    await expectNoAxeViolations(page, "server page (running)");
    await expectReflowAt320(page, "server page (running)");
    expect((await power(page, state.panelURL, id, "stop")).status).toBe(202);
    await waitForRuntime(page, id, "offline", 90_000);
  });

  await test.step("resource edit dialog on the admin server page: axe, Escape returns focus", async () => {
    await page.goto(routes.adminServer(id, "startup"));
    const ui = resources(page);
    await expect(ui.edit).toBeEnabled({ timeout: 30_000 });
    await ui.edit.focus();
    await page.keyboard.press("Enter");
    await expect(ui.dialog).toBeVisible();
    await expect(ui.dialogField.memory).toBeVisible();
    await expectNoAxeViolations(page, "resource edit dialog");
    await expectReflowAt320(page, "resource edit dialog");
    await page.keyboard.press("Escape");
    await expect(ui.dialog).toBeHidden();
    await expect(ui.edit, "focus returns to the dialog's trigger").toBeFocused();
    await expectNoAxeViolations(page, "admin server page");
  });

  await test.step("create form with the SPEC-0004 fields, shared and dedicated", async () => {
    const openForm = async () => {
      await page.goto(routes.newServer);
      const form = serverForm(page);
      await choose(form.node, new RegExp(NODE_NAME));
      await choose(form.egg, new RegExp(`^${NATIVE_EGG_NAME}`, "i"));
      const ui = resources(page);
      await expect(ui.cpuMode).toBeVisible();
      return { ui, dedicated: ui.cpuMode.locator('option[value="dedicated"]') };
    };
    let { ui, dedicated } = await openForm();
    await expectNoAxeViolations(page, "create form (shared CPU)");
    await expectReflowAt320(page, "create form (shared CPU)");
    // Dedicated cores need the node's core topology (SystemInfo v1.3,
    // TASK-0032) and a free core beyond the shared reserve; without them the
    // SPA disables the option and says why (AC-36).
    const node = await adminNode(page, nodeId);
    const cores = node.cpu_cores ?? [];
    if (cores.length === 0) {
      await expect(dedicated, "dedicated without a reported topology").toBeDisabled();
      return;
    }
    // A 2-vCPU CI runner has one physical core, which the reserve keeps
    // (TASK-0234); hosts with more cores also scan the dedicated form.
    if (dedicatableCores(node) > 0) {
      await choose(ui.cpuMode, /dedicated/i);
      await expectNoAxeViolations(page, "create form (dedicated CPU)");
      await expectReflowAt320(page, "create form (dedicated CPU)");
    }
    // Every host: with every core reserved for shared servers, none is free.
    const reserved = node.settings?.reserved_shared_cores ?? 1;
    try {
      expect(
        (await patchNodeSettings(page, state.panelURL, nodeId, { reserved_shared_cores: cores.length }))
          .status,
      ).toBe(200);
      ({ ui, dedicated } = await openForm());
      await expect(dedicated, "dedicated without a free core beyond the reserve").toBeDisabled();
      await expect(ui.cpuMode).toHaveAccessibleDescription(/no core is free beyond/i);
    } finally {
      expect(
        (await patchNodeSettings(page, state.panelURL, nodeId, { reserved_shared_cores: reserved }))
          .status,
      ).toBe(200);
    }
  });
});
