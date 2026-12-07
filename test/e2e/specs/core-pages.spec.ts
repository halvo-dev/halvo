// SPEC-0005 AC-35 (E part, TASK-0046): axe-core, 320 CSS px reflow and
// keyboard operation of the pages SPEC-0005 changed, against the real stack.
// Uses the servers of the network and subuser flows (found by name).
//
// - Admin: node allocations, server list, server page (allocations,
//   startup and lifecycle sections) and its delete confirmation (opened and
//   dismissed with the keyboard; nothing is deleted here).
// - Owner: server list, network, subusers (invite dialog and permission
//   matrix by keyboard; the dialog is dismissed), startup and settings.

import { expect, expectNoAxeViolations, login, type Session, test } from "../harness/fixtures.ts";
import { listServers } from "../harness/network.ts";
import { readState } from "../harness/run-state.ts";
import {
  coreRoutes,
  coreUi,
  expectDiscardPrompt,
  expectNoAccessText,
  expectReflowAt320,
  routes,
} from "../harness/ui.ts";

test.describe.configure({ mode: "serial" });
// TASK-0264: checks the servers of core-network and core-subusers; the sweep
// after it (harness/cleanup.ts) deletes e2e-core-subusers and keeps
// e2e-core-network for core-network-restart.
test.use({ keepServers: ["e2e-core-network"] });

const NETWORK_SERVER = "e2e-core-network";
const SUBUSER_SERVER = "e2e-core-subusers";

async function serverIdByName(session: Session, panelURL: string, name: string): Promise<string> {
  const found = (await listServers(session.page, panelURL)).find((s) => s.name === name);
  if (found === undefined) {
    throw new Error(`no server ${name}: the network or subuser flow did not create it`);
  }
  return found.id;
}

/** axe and reflow on the page at `path`, once `ready` is visible. */
async function checkPage(
  session: Session,
  path: string,
  where: string,
  ready: RegExp,
): Promise<void> {
  const { page } = session;
  await page.goto(path);
  await expect(page.getByRole("heading", { name: ready }).first()).toBeVisible({ timeout: 30_000 });
  await expectNoAxeViolations(page, where);
  await expectReflowAt320(page, where);
}

// AC: SPEC-0005 AC-35
test("AC-35 (E): admin pages of SPEC-0005", async ({ run: state, openSession }) => {
  test.setTimeout(5 * 60_000);
  const admin = await openSession("core-pages-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const node = readState().nodeId ?? "";
  const owner = await openSession("core-pages-admin-lookup", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");
  const id = await serverIdByName(owner, state.panelURL, NETWORK_SERVER);

  // TASK-0297 names the node allocations page "Ports of <node>".
  await checkPage(admin, coreRoutes.nodeAllocations(node), "node allocations", /^ports( of |$)/i);
  await checkPage(admin, coreRoutes.adminServers, "admin server list", /servers/i);
  await checkPage(admin, routes.adminServer(id, "lifecycle"), "admin server page", new RegExp(NETWORK_SERVER));

  await test.step("the delete confirmation opens and closes with the keyboard", async () => {
    const { page } = admin;
    const ui = coreUi(page);
    await ui.deleteServer.focus();
    await page.keyboard.press("Enter");
    await expect(ui.confirmDialog).toBeVisible();
    await expect(ui.confirmDialog).toContainText(NETWORK_SERVER);
    await expectNoAxeViolations(page, "delete confirmation");
    await page.keyboard.press("Escape");
    await expect(ui.confirmDialog).toBeHidden();
    await expect(ui.deleteServer, "focus returns to the trigger").toBeFocused();
  });
});

// AC: SPEC-0005 AC-35
test("AC-35 (E): owner pages of SPEC-0005", async ({ run: state, openSession }) => {
  test.setTimeout(5 * 60_000);
  const owner = await openSession("core-pages-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");
  const { page } = owner;
  const net = await serverIdByName(owner, state.panelURL, NETWORK_SERVER);
  const subs = await serverIdByName(owner, state.panelURL, SUBUSER_SERVER);

  await checkPage(owner, routes.servers, "server list", /servers/i);
  // TASK-0432 (AC-03): no access badge any more; the access is muted text in
  // the row's meta line, shown only when the list mixes access kinds. The
  // owner's list holds only their own servers, so it shows no access at all.
  await expectNoAccessText(page, net);
  // TASK-0297: the network page names its section "Ports".
  await checkPage(owner, coreRoutes.network(net), "network page", /^ports$/i);
  await checkPage(owner, coreRoutes.startup(net), "startup page", /^image and command$/i);
  await checkPage(owner, coreRoutes.settings(net), "settings page", /^name and description$/i);
  // TASK-0294: the heading carries the count ("Subusers 1 of 50").
  await checkPage(owner, coreRoutes.subusers(subs), "subusers page", /^subusers\s*(\d+ of \d+)?$/i);

  await test.step("the invite dialog and the permission matrix by keyboard", async () => {
    const ui = coreUi(page);
    await ui.invite.focus();
    await page.keyboard.press("Enter");
    await expect(ui.inviteDialog).toBeVisible();
    await expect(ui.inviteEmail, "focus moves to the email field").toBeFocused();
    await expectNoAxeViolations(page, "invite dialog");
    await expectReflowAt320(page, "invite dialog");
    // A permission checkbox is reachable with Tab and toggles with Space;
    // its area group (TASK-0294, a closed disclosure) opens with Enter.
    const box = ui.permission("server.console.read");
    const group = ui.permissionGroup("server.console.read");
    const focused = (target: typeof box) => target.evaluate((el) => el === document.activeElement);
    for (let i = 0; i < 40 && !(await focused(group)); i++) {
      await page.keyboard.press("Tab");
    }
    await expect(group, "the permission's group is reachable with Tab").toBeFocused();
    if (!(await group.evaluate((el) => (el.parentElement as HTMLDetailsElement).open))) {
      await page.keyboard.press("Enter");
    }
    for (let i = 0; i < 40 && !(await focused(box)); i++) {
      await page.keyboard.press("Tab");
    }
    await expect(box, "a permission checkbox is reachable with Tab").toBeFocused();
    const before = await box.isChecked();
    await page.keyboard.press("Space");
    expect(await box.isChecked()).toBe(!before);
    // TASK-0302: the invite is a side sheet; with a changed field, closing it
    // asks "Discard your unsaved changes?" (window.confirm) first.
    await expectDiscardPrompt(page, () => page.keyboard.press("Escape"));
    await expect(ui.inviteDialog).toBeHidden();
    await expect(ui.invite, "focus returns to the trigger").toBeFocused();
  });
});
