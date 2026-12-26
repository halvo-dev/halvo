// SPEC-0010 D53 (TASK-0179 AC-05): delegated admins see exactly the sections
// and actions their effective grants hold. `node-admin` holds
// admin.servers.read and admin.servers.suspend on node-1 only; `settings-admin`
// only the settings, health and logs keys. axe in both colour schemes and
// reflow at 320 CSS px with German text.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { openAllNavGroups, pressButton } from "./helpers";

const OWN_SERVER = "/admin/servers/srv_01jd0000000000000000000001";
const OTHER_NODE_SERVER = "/admin/servers/srv_01jd0000000000000000000009";

async function navNames(page: Page): Promise<string[]> {
  const nav = page.getByRole("navigation", { name: "Main" }).locator("visible=true").first();
  await expect(nav.getByRole("link", { name: "Servers", exact: true })).toBeVisible();
  // TASK-0253: groups start closed; a missing entry must mean "not permitted".
  await openAllNavGroups(nav);
  return (await nav.getByRole("link").allTextContents()).map((name) => name.trim());
}

test("a node-restricted admin sees only the server section and only its node's servers", async ({
  page,
}) => {
  await page.goto("/admin/servers?mock=node-admin");
  await expect(page.getByRole("link", { name: "Lobby" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Fremdknoten-Server" })).toHaveCount(0);
  const names = await navNames(page);
  expect(names).toContain("All servers");
  for (const hidden of ["Nodes", "Eggs", "Users", "Roles", "Settings", "Audit log", "Health"]) {
    expect(names).not.toContain(hidden);
  }
  // The server of the own node offers the granted action only.
  await page.goto(`${OWN_SERVER}?tab=lifecycle&mock=node-admin`);
  await expect(page.getByRole("button", { name: "Suspend", exact: true })).toBeVisible();
  for (const name of ["Delete server", "Mark as installed", "Reinstall"]) {
    await expect(page.getByRole("button", { name, exact: true })).toHaveCount(0);
  }
  // Another node's server does not exist for this admin (D4).
  await page.goto(`${OTHER_NODE_SERVER}?mock=node-admin`);
  await expect(page.getByText("Server not found")).toBeVisible();
});

test("a node-restricted admin suspends a server of its node with the keyboard", async ({
  page,
}) => {
  await page.goto(`${OWN_SERVER}?tab=lifecycle&mock=node-admin`);
  await pressButton(page, "Suspend");
  const dialog = page.getByRole("alertdialog");
  await expect(dialog).toBeVisible();
  await expect(dialog.getByRole("button", { name: "Suspend server", exact: true })).toBeVisible();
  await dialog.getByRole("button", { name: "Suspend server", exact: true }).focus();
  await page.keyboard.press("Enter");
  await expect(dialog).toBeHidden();
  await expect(page.getByText(/The server is suspended/).first()).toBeVisible();
  await expect(page.getByRole("button", { name: "Unsuspend", exact: true })).toBeVisible();
});

test("a role holder with only the settings keys reaches the settings but not the users", async ({
  page,
}) => {
  await page.goto("/admin/settings?mock=settings-admin");
  // TASK-0288: the save bar appears on change; the fields are editable.
  await expect(page.getByLabel("Panel name")).toBeEditable();
  await expect(page.locator("[data-settings=read-only]")).toHaveCount(0);
  const names = await navNames(page);
  expect(names).toContain("Settings");
  expect(names).not.toContain("Users");
  await page.goto("/admin/users?mock=settings-admin");
  await expect(page.getByText("You do not have permission to see the users.")).toBeVisible();
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`axe: node-restricted admin's server list and server (${colorScheme})`, async ({ page }) => {
    await page.emulateMedia({ colorScheme });
    await page.goto("/admin/servers?mock=node-admin");
    await expect(page.getByRole("link", { name: "Lobby" })).toBeVisible();
    await expectNoAxeViolations(page);
    await page.goto(`${OWN_SERVER}?tab=lifecycle&mock=node-admin`);
    await expect(page.getByRole("button", { name: "Suspend", exact: true })).toBeVisible();
    await expectNoAxeViolations(page);
  });
}

test.describe("reflow at 320 CSS px with German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  test("no horizontal scroll: node-restricted admin's server list and server", async ({ page }) => {
    await page.goto("/admin/servers?mock=node-admin");
    await expect(page.getByRole("link", { name: "Lobby" })).toBeVisible();
    await expectNoHorizontalScroll(page);
    await page.goto(`${OWN_SERVER}?tab=lifecycle&mock=node-admin`);
    await expect(page.getByRole("button", { name: "Sperren", exact: true })).toBeVisible();
    await expectNoHorizontalScroll(page);
  });
});
