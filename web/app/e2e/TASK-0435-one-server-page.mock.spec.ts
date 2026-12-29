// TASK-0435 (design critique 2026-12-05, "two server pages", "12 tabs"): one
// server page for users and admins. The admin sections live in the tabs where
// they belong behind a quiet "Admin" tag, `/admin/servers/$id` redirects, one
// startup editor with the settings save bar, at most seven entries in the tab
// row with the rarely used sections under "More", and the phone tab row with
// its edge fade and the current tab in view. Screenshots for the task's
// evidence go to the coordinator's folder when HALVO_SHOTS is set.
import { expect, type Page, test } from "@playwright/test";
import {
  expectNoAxeViolations,
  expectNoAxeViolationsWithOpenMenu,
  expectNoHorizontalScroll,
  waitForAnimations,
} from "./axe";
import { clickMenuItem } from "./helpers";

const LOBBY = "/servers/srv_01jd0000000000000000000001";
const SHOTS = process.env.HALVO_SHOTS;

async function shot(page: Page, name: string) {
  if (SHOTS === undefined) return;
  await waitForAnimations(page);
  // The colour-scheme switch before a shot fades its colours (a transition,
  // not an animation); evidence images only, so a short settle is enough.
  await page.waitForTimeout(800);
  await page.screenshot({ path: `${SHOTS}/${name}.png`, fullPage: false });
}

function tabRow(page: Page) {
  return page.getByRole("navigation", { name: "Server sections" });
}

test.describe("1440x900", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  // Task: TASK-0435 AC-03
  test("the tab row has at most seven entries and folds the rest under More", async ({ page }) => {
    await page.goto(`${LOBBY}?mock=servers`);
    const row = tabRow(page);
    await expect(row.getByRole("link", { name: "Overview" })).toBeVisible();
    await expect(row.getByRole("listitem")).toHaveCount(7);
    await expect(row.getByRole("link", { name: "Startup" })).toBeVisible();
    // Keyboard: the menu button opens with Enter and lists links.
    const more = row.getByRole("button", { name: "More" });
    await more.focus();
    await page.keyboard.press("Enter");
    const menu = page.getByRole("menu");
    for (const name of ["Databases", "Network", "Subusers", "Mounts", "Activity", "Webhooks"]) {
      await expect(menu.getByRole("menuitem", { name })).toBeVisible();
    }
    await expectNoAxeViolationsWithOpenMenu(page);
    await page.keyboard.press("Escape");
    await expect(more).toBeFocused();
    await more.click();
    await clickMenuItem(page, "Network");
    await expect(page).toHaveURL(new RegExp(`${LOBBY}/network`));
    // The open section names the menu button, so the current section stays in the row.
    const current = tabRow(page).getByRole("button", { name: /Network/ });
    await expect(current).toHaveAttribute("data-status", "active");
  });

  // Task: TASK-0435 AC-01
  test("an old admin link lands on the tab with the same sections", async ({ page }) => {
    await page.goto("/admin/servers/srv_01jd0000000000000000000001?tab=lifecycle&mock=servers");
    await expect(page).toHaveURL(new RegExp(`${LOBBY}/settings#server-lifecycle$`));
    const group = page.getByRole("region", { name: "Admin sections" });
    await expect(group.getByText("Admin", { exact: true })).toBeVisible();
    await expect(group.getByRole("region", { name: "Status and deletion" })).toBeVisible();
    await expect(group.getByRole("region", { name: "Install" })).toBeVisible();
  });

  // Task: TASK-0435 AC-01
  test("settings with the admin sections: axe in both schemes and the admin screenshot", async ({
    page,
  }) => {
    await page.goto(`${LOBBY}/settings?mock=servers`);
    const group = page.getByRole("region", { name: "Admin sections" });
    const toggle = group.getByRole("switch", { name: "Show admin sections" });
    await expect(toggle).not.toBeChecked();
    await toggle.check();
    await expect(group.getByRole("region", { name: "Placement and ownership" })).toBeVisible();
    await expect(group.getByRole("region", { name: "Owner and external ID" })).toBeVisible();
    for (const colorScheme of ["dark", "light"] as const) {
      await page.emulateMedia({ colorScheme });
      await expectNoAxeViolations(page);
    }
    await page.emulateMedia({ colorScheme: "dark" });
    await shot(page, "admin-settings-1440");
    await group.scrollIntoViewIfNeeded();
    await shot(page, "admin-settings-admin-group-1440");
  });

  // Task: TASK-0435 AC-02
  test("one startup editor: the command as one block and the settings save bar", async ({
    page,
  }) => {
    await page.goto(`${LOBBY}/startup?mock=servers#server-startup`);
    const command = page.getByRole("region", { name: "Image and command" });
    const line = command.locator("[data-command-line]").first();
    await expect(line).toBeVisible();
    await expect(line.locator("mark[data-placeholder]").first()).toBeVisible();
    await expect(command.getByRole("list", { name: "Arguments" })).toHaveCount(0);
    await expect(command.getByLabel("Egg", { exact: true })).toBeVisible();
    await expect(page.getByRole("region", { name: "Unsaved changes" })).toHaveCount(0);
    await command.getByLabel("Reinstall the server after saving").check();
    const bar = page.getByRole("region", { name: "Unsaved changes" });
    await expect(bar).toContainText("1 unsaved change");
    for (const colorScheme of ["dark", "light"] as const) {
      await page.emulateMedia({ colorScheme });
      await expectNoAxeViolations(page);
    }
    await page.emulateMedia({ colorScheme: "dark" });
    await shot(page, "admin-startup-1440");
    await bar.getByRole("button", { name: "Discard" }).click();
    await expect(bar).toHaveCount(0);
  });

  // Task: TASK-0435 AC-04
  test("a subuser sees only their sections and no admin words", async ({ page }) => {
    await page.goto(`${LOBBY}/settings?mock=subuser`);
    await expect(page.getByRole("region", { name: "About this server" })).toBeVisible();
    await expect(page.getByRole("region", { name: "Admin sections" })).toHaveCount(0);
    await expect(page.getByText("Admin", { exact: true })).toHaveCount(0);
    await expect(page.getByText(/External ID|Lifecycle|Placement and ownership/)).toHaveCount(0);
    expect(await tabRow(page).getByRole("listitem").count()).toBeLessThanOrEqual(7);
    for (const colorScheme of ["dark", "light"] as const) {
      await page.emulateMedia({ colorScheme });
      await expectNoAxeViolations(page);
    }
    await page.emulateMedia({ colorScheme: "dark" });
    await shot(page, "subuser-settings-1440");
  });
});

test.describe("390x844", () => {
  test.use({ viewport: { width: 390, height: 844 } });

  // Task: TASK-0435 AC-03
  test("the phone tab row fades at its edge and keeps the current tab in view", async ({
    page,
  }) => {
    await page.goto(`${LOBBY}/settings?mock=servers`);
    const list = tabRow(page).getByRole("list");
    await expect(list).toHaveAttribute("data-more-start", "true");
    const current = tabRow(page).getByRole("link", { name: "Settings" });
    await expect(current).toBeInViewport();
    await expectNoHorizontalScroll(page);
    await shot(page, "admin-settings-390");
    await page.goto(`${LOBBY}?mock=servers`);
    await expect(tabRow(page).getByRole("list")).toHaveAttribute("data-more-end", "true");
    await expect(tabRow(page).getByRole("link", { name: "Overview" })).toBeInViewport();
  });

  // Task: TASK-0435 AC-04
  test("the subuser's settings on a phone", async ({ page }) => {
    await page.goto(`${LOBBY}/settings?mock=subuser`);
    await expect(page.getByRole("region", { name: "About this server" })).toBeVisible();
    await expectNoHorizontalScroll(page);
    await shot(page, "subuser-settings-390");
  });
});
