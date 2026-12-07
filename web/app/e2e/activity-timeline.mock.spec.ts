// TASK-0286 (P-01): the activity timeline on the server activity, the account
// activity and the audit log: keyboard-only use of the row disclosure (detail
// pane beside the timeline at 1440 px, a dialog sheet on phones), runs of
// identical events, axe in both colour schemes with the pane, the sheet and
// the filter popovers open, reflow at 320 CSS px, no CSP violation, and
// screenshots at 1440 and 390 px in dark and light for the task's Results.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { RETRIED_ERROR_TIMEOUT, recordCspViolations, unexpectedCspViolations } from "./helpers";

const LOBBY = "srv_01jd0000000000000000000001";
const PAGES = [
  {
    name: "server-activity",
    path: `/servers/${LOBBY}/activity?mock=servers`,
    list: "Activity of Lobby",
  },
  { name: "account-activity", path: "/account/activity?mock=servers", list: "Account activity" },
  { name: "audit-log", path: "/admin/activity?mock=servers", list: "Audit log" },
] as const;

async function open(page: Page, path: string, list: string) {
  await page.goto(path);
  await expect(page.getByRole("list", { name: list })).toBeVisible();
}

test.describe("wide: the detail pane", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  test("keyboard: open an entry in the pane and close it again", async ({ page }) => {
    const violations = await recordCspViolations(page);
    await open(page, "/admin/activity?mock=servers", "Audit log");
    const pane = page.getByRole("region", { name: "Entry details" });
    await expect(pane.getByRole("heading", { name: "Overview" })).toBeVisible();
    const row = page.getByRole("button", { name: /^Details: admin changed the panel settings/ });
    await row.focus();
    await page.keyboard.press("Enter");
    await expect(row).toHaveAttribute("aria-expanded", "true");
    await expect(row).toBeFocused();
    await expect(pane.getByText("admin:settings.update")).toBeVisible();
    await page.keyboard.press("Enter");
    await expect(row).toHaveAttribute("aria-expanded", "false");
    await expect(pane.getByRole("heading", { name: "Overview" })).toBeVisible();
    expect(unexpectedCspViolations(await violations())).toEqual([]);
  });

  test("a run of failed sign-ins expands to every event", async ({ page }) => {
    await open(page, "/admin/activity?mock=servers", "Audit log");
    const run = page.locator("[data-run]").first();
    await expect(run).toContainText("4×");
    await expect(run.getByRole("button", { name: /^Show the 4 entries/ })).toBeVisible();
    // The name changes with the state ("Show"/"Hide"), so the toggle is found by what it controls.
    const toggle = run.locator("button[aria-controls]").first();
    await toggle.focus();
    await page.keyboard.press("Enter");
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
    await expect(run.locator("[data-event-id]")).toHaveCount(4);
    // The fifth failed sign-in came from another address: its own row.
    await expect(page.getByText("198.51.100.23")).toBeVisible();
  });

  for (const colorScheme of ["dark", "light"] as const) {
    for (const target of PAGES) {
      test(`axe and screenshot: ${target.name} with the pane (${colorScheme})`, async ({
        page,
      }, testInfo) => {
        await page.emulateMedia({ colorScheme });
        await open(page, target.path, target.list);
        await expectNoAxeViolations(page);
        await page
          .getByRole("button", { name: /^Details:/ })
          .nth(1)
          .click();
        await waitForAnimations(page);
        await expectNoAxeViolations(page);
        await page.screenshot({
          path: testInfo.outputPath(`${target.name}-1440-${colorScheme}.png`),
        });
      });
    }

    test(`axe: audit log filter popovers (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await open(page, "/admin/activity?mock=servers", "Audit log");
      await page.getByRole("button", { name: /^Period/ }).click();
      await expect(page.getByLabel("From")).toBeVisible();
      await waitForAnimations(page);
      await expectNoAxeViolations(page);
      await page.keyboard.press("Escape");
      await page.getByRole("button", { name: /^Advanced/ }).click();
      await expect(page.getByLabel("Actor ID")).toBeVisible();
      await waitForAnimations(page);
      await expectNoAxeViolations(page);
    });
  }
});

test.describe("phone: the details as a sheet", () => {
  test.use({ viewport: { width: 390, height: 844 } });

  test("keyboard: the sheet takes focus, Escape returns it to the row", async ({ page }) => {
    await open(page, "/account/activity?mock=servers", "Account activity");
    await expect(page.getByRole("region", { name: "Entry details" })).toHaveCount(0);
    const row = page.getByRole("button", { name: /^Details:/ }).first();
    await row.focus();
    await page.keyboard.press("Enter");
    const sheet = page.getByRole("dialog", { name: "Entry details" });
    await expect(sheet).toBeVisible();
    await expect(sheet.getByText("server:file.rename")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(sheet).toBeHidden();
    await expect(row).toBeFocused();
  });

  for (const colorScheme of ["dark", "light"] as const) {
    for (const target of PAGES) {
      test(`axe and screenshot: ${target.name} (${colorScheme})`, async ({ page }, testInfo) => {
        await page.emulateMedia({ colorScheme });
        await open(page, target.path, target.list);
        await expectNoAxeViolations(page);
        await page.screenshot({
          path: testInfo.outputPath(`${target.name}-390-${colorScheme}.png`),
        });
        await page
          .getByRole("button", { name: /^Details:/ })
          .first()
          .click();
        await expect(page.getByRole("dialog")).toBeVisible();
        await waitForAnimations(page);
        await expectNoAxeViolations(page);
        await page.screenshot({
          path: testInfo.outputPath(`${target.name}-390-sheet-${colorScheme}.png`),
        });
      });
    }
  }
});

test.describe("reflow at 320 CSS px with German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  for (const target of PAGES) {
    test(`${target.name}: no horizontal scroll, also with the sheet open`, async ({ page }) => {
      await page.goto(target.path);
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await expect(page.locator("[data-event-id], [data-run]").first()).toBeVisible();
      await expectNoHorizontalScroll(page);
      await page
        .getByRole("button", { name: /^Details:/ })
        .first()
        .click();
      await expect(page.getByRole("dialog")).toBeVisible();
      await expectNoHorizontalScroll(page);
    });
  }

  test("empty, loading and error states", async ({ page }) => {
    await page.goto("/admin/activity?mock=empty");
    await expect(page.getByText("Noch keine Aktivität aufgezeichnet")).toBeVisible();
    await expectNoHorizontalScroll(page);
    await page.goto("/account/activity?mock=loading");
    await expect(page.locator("[data-activity-loading]")).toBeVisible();
    await expectNoHorizontalScroll(page);
    await page.goto("/account/activity?mock=error");
    await expect(page.getByRole("alert")).toContainText("Kontoaktivität konnte nicht", {
      timeout: RETRIED_ERROR_TIMEOUT,
    });
    await expectNoHorizontalScroll(page);
  });
});
