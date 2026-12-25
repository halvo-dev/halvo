import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";

// TASK-0278: the richer server lists with one, three and twelve servers
// (mock scenarios `servers-one`, `servers`, `servers-many`). The reports of
// the mock are sampled at its FIXED_NOW, so the clock is pinned there to see
// them as fresh.

const FIXED_NOW = new Date("2026-11-23T10:00:00Z");

// TASK-0432: one table for every count; one to three servers get roomy rows
// (TASK-0278's cards are gone).
const SCENARIOS = [
  { scenario: "servers-one", count: 1, layout: "roomy" },
  { scenario: "servers", count: 3, layout: "roomy" },
  { scenario: "servers-many", count: 12, layout: "compact" },
] as const;

async function open(page: Page, path: string) {
  await page.clock.setFixedTime(FIXED_NOW);
  await page.goto(path);
  await expect(page.getByRole("region", { name: "Summary" })).toBeVisible();
}

for (const { scenario, count, layout } of SCENARIOS) {
  test.describe(`/servers with ${count} server(s)`, () => {
    // Task: TASK-0278 AC-01, AC-02, AC-03, AC-04, AC-Q
    for (const scheme of ["dark", "light"] as const) {
      test(`${layout} table, summary and rail pass axe in ${scheme}`, async ({ page }) => {
        await page.emulateMedia({ colorScheme: scheme });
        await page.setViewportSize({ width: 1440, height: 1000 });
        await open(page, `/servers?mock=${scenario}`);
        await expect(page.locator("[data-server-row]")).toHaveCount(count);
        await expect(page.getByRole("table", { name: "Servers" })).toHaveAttribute(
          "data-server-table",
          layout,
        );
        await expect(page.locator('[data-slot="server-thumb"]').first()).toBeVisible();
        const rail = page.getByRole("complementary", { name: "About these servers" });
        await expect(rail.getByRole("list", { name: "Recent activity" })).toBeVisible();
        await expect(rail.getByRole("region", { name: "Tip" })).toBeVisible();
        await waitForAnimations(page);
        await expectNoAxeViolations(page);
      });
    }

    // Task: TASK-0278 AC-Q
    test("reflows at 320 px without a sideways scroll", async ({ page }) => {
      await page.setViewportSize({ width: 320, height: 900 });
      await open(page, `/servers?mock=${scenario}`);
      await expectNoHorizontalScroll(page);
    });
  });
}

// Task: TASK-0278 AC-03
// Alpenglow: the picture of a server replaces the terrain glyph of its egg
// family; the family stays readable as the software in the second line.
test("shows a picture and the software in each row", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await open(page, "/servers?mock=servers-many");
  const rows = page.locator("[data-server-row]");
  await expect(rows).toHaveCount(12);
  await expect(page.locator('[data-server-row] [data-slot="server-thumb"]:visible')).toHaveCount(
    12,
  );
  for (const facts of await rows.locator("[data-row-meta]").allTextContents()) {
    expect(facts.trim()).not.toBe("");
  }
});

// Task: TASK-0278 AC-02
test("the row quick actions appear on keyboard focus and start a server", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await open(page, "/servers?mock=servers-many");
  const row = page.locator('[data-server-row="srv_01jd0000000000000000000002"]');
  const actions = row.getByRole("group", { name: /^Actions for Survival/ });
  await row.getByRole("link", { name: /^Survival-Weltenbummler/ }).focus();
  // The address (with its copy button) stands under the name.
  await page.keyboard.press("Tab");
  await expect(row.getByRole("button", { name: /^Copy the address of Survival/ })).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(actions.getByRole("link", { name: "Console" })).toBeFocused();
  await waitForAnimations(page);
  expect(
    await actions.evaluate(
      // The floating wrapper of the group carries the hover/focus opacity.
      (node) => getComputedStyle(node.parentElement as Element).opacity,
    ),
  ).toBe("1");
  await page.keyboard.press("Tab");
  const start = actions.getByRole("button", { name: "Start" });
  await expect(start).toBeFocused();
  const power = page.waitForRequest(
    (request) => request.method() === "POST" && request.url().endsWith("/power"),
  );
  await page.keyboard.press("Enter");
  expect((await power).postDataJSON()).toEqual({ action: "start" });
});

// Task: TASK-0278 AC-01, AC-02, AC-04
// TASK-0432 AC-06: the same table as /servers; the admin list item has no
// usage, so the strip shows the state counts (coordinator decision, option C).
test("the admin list shows the server table, state counts and the audit rail", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await open(page, "/admin/servers?mock=servers");
  await expect(page.locator("[data-server-row]")).toHaveCount(3);
  await expect(page.locator('[data-summary="running"] dd')).toBeVisible();
  const rail = page.getByRole("complementary", { name: "About these servers" });
  await expect(rail.getByRole("link", { name: "Audit log" })).toBeVisible();
  await waitForAnimations(page);
  await expectNoAxeViolations(page);
});

// Task: TASK-0278 AC-01
test("the admin list keeps the table with state counts for twelve servers", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await open(page, "/admin/servers?mock=servers-many");
  await expect(page.getByRole("table")).toBeVisible();
  await expect(page.locator('[data-summary="running"] dd')).toHaveText("5");
  await waitForAnimations(page);
  await expectNoAxeViolations(page);
});
