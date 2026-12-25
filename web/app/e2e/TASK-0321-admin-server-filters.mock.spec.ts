// TASK-0321: /admin/servers with the aligned filter toolbar (search, state,
// node, egg, owner) in the URL, the empty filter result, and the row menu
// whose Edit opens the admin details form in a side sheet. axe in both colour
// schemes (toolbar, open menu, open sheet, empty result), no horizontal scroll
// at 390 and 320 CSS px, and the viewport budget (density rule 9).
// Screenshots go to TASK0321_SHOTS when it is set.
import { join } from "node:path";
import { expect, type Page, test } from "@playwright/test";
import {
  expectNoAxeViolations,
  expectNoAxeViolationsWithOpenMenu,
  expectNoHorizontalScroll,
  waitForAnimations,
} from "./axe";

const FIXED_NOW = new Date("2026-11-23T10:00:00Z");
const LIST = "/admin/servers?mock=servers-many";
const VIEWPORTS = [
  { width: 1440, height: 900 },
  { width: 1280, height: 800 },
  { width: 390, height: 844 },
] as const;

async function open(page: Page, path: string) {
  await page.clock.setFixedTime(FIXED_NOW);
  await page.goto(path);
  await expect(page.getByRole("heading", { name: "All servers" })).toBeVisible();
}

async function shot(page: Page, name: string) {
  const dir = process.env.TASK0321_SHOTS;
  if (dir === undefined) return;
  await waitForAnimations(page);
  await page.screenshot({ path: join(dir, `${name}.png`), fullPage: false });
}

function toolbar(page: Page) {
  return page.locator('search[aria-label="Filter servers"]');
}

for (const scheme of ["dark", "light"] as const) {
  // Task: TASK-0321 AC-02, AC-04
  test(`toolbar, table and the empty filter result pass axe in ${scheme}`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: scheme });
    await page.setViewportSize({ width: 1280, height: 800 });
    await open(page, LIST);
    await expect(page.getByRole("table")).toBeVisible();
    // Alpenglow: node, egg and owner are in the "Filters" panel.
    await toolbar(page).getByRole("button", { name: "Filters" }).click();
    await expect(toolbar(page).getByLabel("Node")).toBeVisible();
    await waitForAnimations(page);
    await expectNoAxeViolations(page);
    await toolbar(page).getByLabel("State").selectOption("running");
    await expect(page).toHaveURL(/state=running/);
    await expect(page.getByRole("button", { name: "Reset filters" })).toBeVisible();
    await toolbar(page).getByLabel("State").selectOption("suspended");
    await toolbar(page).getByLabel("Search servers").fill("no such server");
    await toolbar(page).getByRole("button", { name: "Search" }).click();
    await expect(
      page.getByRole("heading", { name: "No server matches these filters." }),
    ).toBeVisible();
    await waitForAnimations(page);
    await expectNoAxeViolations(page);
    await shot(page, `empty-1280-${scheme}`);
  });

  // Task: TASK-0321 AC-01
  test(`row menu and edit sheet pass axe in ${scheme}`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: scheme });
    await page.setViewportSize({ width: 1440, height: 900 });
    await open(page, LIST);
    const menu = page.getByRole("button", { name: /^Actions for / }).first();
    await menu.click();
    await expect(page.getByRole("menuitem", { name: "Edit" })).toBeVisible();
    await expectNoAxeViolationsWithOpenMenu(page);
    await shot(page, `menu-1440-${scheme}`);
    await page.getByRole("menuitem", { name: "Edit" }).click();
    const sheet = page.getByRole("dialog", { name: /^Edit / });
    await expect(sheet.getByLabel("Name", { exact: true })).toBeVisible();
    await waitForAnimations(page);
    await expectNoAxeViolations(page);
    await shot(page, `sheet-1440-${scheme}`);
  });
}

// Task: TASK-0321 AC-01
test("edits a name from the list, keeps the focus and updates the row", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await open(page, LIST);
  const menu = page.getByRole("button", { name: /^Actions for / }).first();
  const name = ((await menu.getAttribute("aria-label")) ?? "").replace("Actions for ", "");
  await menu.focus();
  await page.keyboard.press("Enter");
  await page.getByRole("menuitem", { name: "Edit" }).click();
  // The title follows the saved name.
  const sheet = page.getByRole("dialog", { name: /^Edit / });
  await expect(sheet).toHaveAccessibleName(`Edit ${name}`);
  const field = sheet.getByLabel("Name", { exact: true });
  await field.fill("Renamed in place");
  await sheet.getByRole("button", { name: "Save details" }).click();
  await expect(sheet.getByText("Details saved.")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(sheet).toHaveCount(0);
  await expect(page.getByRole("link", { name: "Renamed in place" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Actions for Renamed in place" })).toBeFocused();
});

// Task: TASK-0321 AC-02, AC-04
test("filters survive a reload and the owner picker opens in the filter panel", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await open(page, `${LIST}&state=transitioning`);
  await expect(toolbar(page).getByLabel("State")).toHaveValue("transitioning");
  await page.reload();
  await expect(toolbar(page).getByLabel("State")).toHaveValue("transitioning");
  await toolbar(page).getByRole("button", { name: "Filters" }).click();
  const owner = toolbar(page).getByRole("button", { name: "Owner" });
  await owner.click();
  await expect(toolbar(page).getByLabel("Find a user by name or email")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(toolbar(page).getByLabel("Find a user by name or email")).toHaveCount(0);
  await expect(owner).toBeFocused();
});

// Task: TASK-0321 AC-02
test("the toolbar lines up in one row from 1280 px and wraps cleanly at 390 and 320", async ({
  page,
}) => {
  for (const viewport of VIEWPORTS) {
    await page.setViewportSize(viewport);
    await open(page, LIST);
    await expect(page.getByRole("table")).toBeVisible();
    if (viewport.width >= 1280) {
      // The search input and every filter control share one top line.
      const tops = await toolbar(page)
        .locator("input[type=search], select, button[aria-expanded]")
        .evaluateAll((elements) =>
          elements.map((element) => Math.round(element.getBoundingClientRect().top)),
        );
      expect(new Set(tops).size).toBe(1);
    }
    await expectNoHorizontalScroll(page);
    const ratio = await page.evaluate(
      () => document.documentElement.scrollHeight / window.innerHeight,
    );
    test.info().annotations.push({
      type: "measure",
      description: `${viewport.width}x${viewport.height} scrollHeight/innerHeight=${ratio.toFixed(2)}`,
    });
    await shot(page, `list-${viewport.width}`);
  }
  await page.setViewportSize({ width: 320, height: 800 });
  await open(page, LIST);
  await expectNoHorizontalScroll(page);
});
