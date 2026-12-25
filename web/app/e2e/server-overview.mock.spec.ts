// TASK-0292 (page audit P-02): the console-first server overview. Keyboard use
// of the power overflow menu and the diagnostics disclosure, the usage tiles in
// one row above the full-width console (Alpenglow), the tab row's edge fade on phones, axe in both
// colour schemes for every state (running, offline, crash loop, suspended),
// reflow at 320 CSS px in German, no CSP violation, and screenshots at 1440
// and 390 px in dark and light for the task's Results.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { recordCspViolations, unexpectedCspViolations } from "./helpers";

const LOBBY = "/servers/srv_01jd0000000000000000000001";
const SURVIVAL = "/servers/srv_01jd0000000000000000000002";

const STATES = [
  { name: "running", path: `${LOBBY}?mock=servers` },
  { name: "offline", path: `${SURVIVAL}?mock=servers` },
  { name: "crashlocked", path: `${LOBBY}?mock=parity` },
  { name: "suspended", path: `${LOBBY}?mock=suspended` },
] as const;

async function open(page: Page, path: string) {
  await page.goto(path);
  await expect(page.getByRole("heading", { level: 2, name: "Console" })).toBeVisible();
  await expect(page.locator("[data-live-charts]")).toBeVisible();
}

test.describe("wide: tiles above the console", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  test("the usage tiles sit above the console, which takes the full width and half the height", async ({
    page,
  }) => {
    const violations = await recordCspViolations(page);
    await open(page, `${LOBBY}?mock=servers`);
    const output = page.getByRole("region", { name: "Console output" });
    await expect(output).toContainText("Halvo test server ready");
    const consoleBox = await page
      .getByRole("region", { name: "Console", exact: true })
      .first()
      .boundingBox();
    const meters = await page.locator("[data-live-charts]").boundingBox();
    expect(consoleBox).not.toBeNull();
    expect(meters).not.toBeNull();
    if (consoleBox !== null && meters !== null) {
      expect(consoleBox.y).toBeGreaterThan(meters.y + meters.height - 1);
      expect(Math.abs(consoleBox.x - meters.x)).toBeLessThanOrEqual(1);
      expect(Math.abs(consoleBox.width - meters.width)).toBeLessThanOrEqual(1);
      expect(consoleBox.height).toBeGreaterThanOrEqual(900 * 0.5);
    }
    // CPU, memory, disk and network: one row of four.
    const tops = await page
      .locator("[data-live-charts] [data-usage]")
      .evaluateAll((tiles) => tiles.map((tile) => Math.round(tile.getBoundingClientRect().top)));
    expect(tops).toHaveLength(4);
    expect(new Set(tops).size).toBe(1);
    // The resource facts are one closed disclosure.
    await expect(page.getByText("Disk limit")).toBeHidden();
    expect(unexpectedCspViolations(await violations())).toEqual([]);
  });

  test("keyboard: kill from the overflow menu, Escape returns the focus", async ({ page }) => {
    await open(page, `${LOBBY}?mock=servers`);
    const more = page.getByRole("button", { name: "More power actions" });
    await more.focus();
    await page.keyboard.press("Enter");
    const kill = page.getByRole("menuitem", { name: "Kill" });
    await expect(kill).toBeVisible();
    await kill.focus();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("alertdialog", { name: "Kill Lobby?" });
    await expect(dialog).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(more).toBeFocused();
  });

  test("keyboard: the diagnostics disclosure opens with Enter", async ({ page }) => {
    await open(page, `${LOBBY}?mock=servers`);
    const summary = page.locator("[data-diagnostics] > summary");
    await expect(summary).toContainText("Diagnostics");
    await summary.focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("region", { name: "Resources" })).toBeVisible();
    await expect(page.getByText("Effective command line")).toBeVisible();
  });

  test("offline: the start call sits in the console's command row", async ({ page }) => {
    await open(page, `${SURVIVAL}?mock=servers`);
    const box = page.locator("[data-console-box]");
    await expect(box.getByRole("button", { name: "Start the server" })).toBeVisible();
    await expect(box.getByText("Start the server to send commands.")).toBeVisible();
    await expect(box.getByRole("textbox", { name: "Console command" })).toBeDisabled();
    // The state itself stands once, in the header.
    await expect(page.locator("[data-header-badges]").getByRole("status")).toHaveText("Offline");
  });

  for (const colorScheme of ["dark", "light"] as const) {
    for (const state of STATES) {
      test(`axe and screenshot: ${state.name} (${colorScheme})`, async ({ page }, testInfo) => {
        await page.emulateMedia({ colorScheme });
        await open(page, state.path);
        await waitForAnimations(page);
        await expectNoAxeViolations(page);
        await page.screenshot({
          path: testInfo.outputPath(`server-overview-${state.name}-1440-${colorScheme}.png`),
          fullPage: true,
        });
      });
    }
  }
});

test.describe("phone", () => {
  test.use({ viewport: { width: 390, height: 844 } });

  test("the tab row scrolls sideways and fades at the end with more tabs", async ({ page }) => {
    await open(page, `${LOBBY}?mock=servers`);
    const tabs = page.getByRole("navigation", { name: "Server sections" }).getByRole("list");
    await expect(tabs).toHaveAttribute("data-more-end", "true");
    await expect(tabs).not.toHaveAttribute("data-more-start", "true");
    await tabs.evaluate((list) => {
      list.scrollLeft = list.scrollWidth;
    });
    await expect(tabs).toHaveAttribute("data-more-start", "true");
    await expect(tabs).not.toHaveAttribute("data-more-end", "true");
    await expectNoHorizontalScroll(page);
  });

  for (const colorScheme of ["dark", "light"] as const) {
    for (const state of STATES) {
      test(`axe and screenshot: ${state.name} (${colorScheme})`, async ({ page }, testInfo) => {
        await page.emulateMedia({ colorScheme });
        await open(page, state.path);
        await waitForAnimations(page);
        await expectNoAxeViolations(page);
        await page.screenshot({
          path: testInfo.outputPath(`server-overview-${state.name}-390-${colorScheme}.png`),
          fullPage: true,
        });
      });
    }
  }
});

test.describe("reflow at 320 CSS px with German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  for (const state of STATES) {
    test(`320 px German: ${state.name}`, async ({ page }) => {
      await page.goto(state.path);
      await expect(page.getByRole("heading", { level: 2, name: "Konsole" })).toBeVisible();
      await page.getByText("Diagnose", { exact: true }).click();
      await expectNoHorizontalScroll(page);
    });
  }
});
