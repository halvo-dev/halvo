// TASK-0287 (P-06 of the page audit): the health page as a status board.
// Keyboard operation of the disclosures, axe in both themes with the raw data
// and a passed group open, and reflow at 320 px.
import { expect, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";

test.describe("health status board", () => {
  // Task: TASK-0287 AC-03
  test("opens the raw data and the passed checks with the keyboard", async ({ page }) => {
    await page.goto("/admin/health?mock=servers");
    await expect(page.getByRole("heading", { name: "1 check failed, 2 warnings" })).toBeVisible();
    const daemons = page.locator("[data-check=daemons]");
    await expect(daemons).toContainText("1 of 3 nodes has been offline for more than 5 minutes.");
    // §3.2: the raw names are only behind the disclosure.
    await expect(daemons.getByText("outdated", { exact: true })).toBeHidden();
    const raw = daemons.locator("[data-raw] > summary");
    await raw.focus();
    await page.keyboard.press("Enter");
    await expect(daemons.getByText("outdated", { exact: true })).toBeVisible();
    // The OK checks of a group fold into one line with the count.
    const data = page.locator("[data-group=data]");
    await expect(data.locator("[data-check=database]")).toBeHidden();
    await data.locator("[data-passed] > summary").focus();
    await page.keyboard.press("Space");
    await expect(data.locator("[data-check=database]")).toBeVisible();
    await expect(data).toContainText("Answered in 3 ms.");
    // A finding links to where it is fixed.
    await daemons.getByRole("link", { name: "Open the nodes" }).click();
    await expect(page).toHaveURL(/\/admin\/nodes/);
  });

  for (const scheme of ["dark", "light"] as const) {
    // Task: TASK-0287 AC-03
    test(`has no axe violations in ${scheme} with the disclosures open`, async ({ page }) => {
      await page.emulateMedia({ colorScheme: scheme });
      await page.goto("/admin/health?mock=servers");
      await page.locator("[data-check=daemons] [data-raw] > summary").click();
      await page.locator("[data-group=data] [data-passed] > summary").click();
      await expect(page.locator("[data-check=database]")).toBeVisible();
      await expectNoAxeViolations(page);
    });
  }

  // Task: TASK-0287 AC-03
  test("reflows at 320 px, also before the first run", async ({ page }) => {
    await page.setViewportSize({ width: 320, height: 720 });
    await page.goto("/admin/health?mock=servers");
    await page.locator("[data-check=daemons] [data-raw] > summary").click();
    await expect(page.locator("[data-check=daemons] dl")).toBeVisible();
    await expectNoHorizontalScroll(page);
    await page.goto("/admin/health?mock=empty");
    await expect(page.locator("[data-empty=health]")).toBeVisible();
    await expectNoHorizontalScroll(page);
    await expectNoAxeViolations(page);
  });
});
