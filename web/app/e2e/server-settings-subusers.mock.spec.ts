// TASK-0294 (page audit P-03): the server settings page ("Über diesen Server",
// form, danger zone) and the subusers table with presets in the invite dialog.
// Keyboard use of presets and area disclosures, axe in both colour schemes,
// reflow at 320 CSS px in German, no CSP violation, and screenshots at 1440
// and 390 px in dark and light for the task's Results.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { recordCspViolations, unexpectedCspViolations } from "./helpers";

const SERVER = "/servers/srv_01jd0000000000000000000001";

interface Target {
  name: string;
  open: (page: Page) => Promise<void>;
  /** Dialogs are shot at the viewport, pages in full. */
  fullPage: boolean;
}

const targets: Target[] = [
  {
    name: "server-settings",
    fullPage: true,
    open: async (page) => {
      await page.goto(`${SERVER}/settings?mock=servers`);
      await expect(page.getByRole("region", { name: "Über diesen Server" })).toBeVisible();
      await expect(page.getByText(/^admin\./)).toBeVisible();
    },
  },
  {
    name: "server-subusers",
    fullPage: true,
    open: async (page) => {
      await page.goto(`${SERVER}/subusers?mock=servers`);
      await expect(page.getByRole("table", { name: "Unterbenutzer von Lobby" })).toBeVisible();
    },
  },
  {
    name: "server-subusers-invite",
    fullPage: false,
    open: async (page) => {
      await page.goto(`${SERVER}/subusers?mock=servers`);
      await page.getByRole("button", { name: "Unterbenutzer einladen" }).click();
      const dialog = page.getByRole("dialog");
      await dialog.getByRole("button", { name: "Moderation" }).click();
      await dialog.locator('details[data-group="files"] > summary').click();
      await expect(
        dialog.getByRole("checkbox", { name: "Ordner auflisten und Dateidetails ansehen." }),
      ).toBeVisible();
    },
  },
  {
    name: "server-subusers-self",
    fullPage: true,
    open: async (page) => {
      await page.goto(`${SERVER}/subusers?mock=subuser`);
      await expect(page.getByRole("region", { name: "Ihr Zugriff" })).toBeVisible();
    },
  },
];

test.describe("German, both widths and schemes", () => {
  test.use({ locale: "de-DE" });
  for (const width of [1440, 390] as const) {
    for (const colorScheme of ["dark", "light"] as const) {
      for (const target of targets) {
        // Task: TASK-0294 AC-03
        test(`axe and screenshot: ${target.name} ${width} (${colorScheme})`, async ({
          page,
        }, testInfo) => {
          const violations = await recordCspViolations(page);
          await page.setViewportSize({ width, height: width === 1440 ? 900 : 844 });
          await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
          await target.open(page);
          await waitForAnimations(page);
          await expectNoAxeViolations(page);
          await expectNoHorizontalScroll(page);
          await page.screenshot({
            path: testInfo.outputPath(`${target.name}-${width}-${colorScheme}.png`),
            fullPage: target.fullPage,
          });
          expect(unexpectedCspViolations(await violations())).toEqual([]);
        });
      }
    }
  }
});

test.describe("reflow at 320 CSS px with long German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });
  for (const target of targets) {
    // Task: TASK-0294 AC-03
    test(`no horizontal scroll: ${target.name}`, async ({ page }) => {
      await target.open(page);
      await expectNoHorizontalScroll(page);
    });
  }
});

test.describe("keyboard (AC-03)", () => {
  // Task: TASK-0294 AC-01, AC-03
  test("pick a preset, open an area and change a box with the keyboard only", async ({ page }) => {
    await page.goto(`${SERVER}/subusers?mock=servers`);
    // TASK-0298: the row menu opens the dialog; the focus returns to the menu button.
    const trigger = page.getByRole("button", { name: "Actions for player@example.com" });
    await trigger.focus();
    await page.keyboard.press("Enter");
    const item = page.getByRole("menuitem", { name: "Edit permissions" });
    await expect(item).toBeFocused();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog", { name: "Permissions of player@example.com" });
    const preset = dialog.getByRole("button", { name: "Console" });
    await preset.focus();
    await page.keyboard.press("Enter");
    await expect(preset).toHaveAttribute("aria-pressed", "true");
    const summary = dialog.locator('details[data-group="console"] > summary');
    await expect(summary).toContainText("2 of 2");
    await summary.focus();
    await page.keyboard.press("Enter");
    const box = dialog.getByRole("checkbox", { name: "Send console commands." });
    await expect(box).toBeVisible();
    await box.focus();
    await page.keyboard.press("Space");
    await expect(box).not.toBeChecked();
    await expect(summary).toContainText("1 of 2");
    await expect(preset).toHaveAttribute("aria-pressed", "false");
    await dialog.getByRole("button", { name: "Save permissions" }).focus();
    await page.keyboard.press("Enter");
    await expect(dialog).toBeHidden();
    await expect(trigger).toBeFocused();
    const row = page.getByRole("row", { name: /player@example\.com/ });
    await expect(row.getByText("Console (read only)")).toBeVisible();
    await expect(row.getByText("Power")).toBeVisible();
  });

  // Task: TASK-0294 AC-02, AC-03; TASK-0322 AC-04 (one Server ID row replaces the disclosure)
  test("the server ID is shown once and can be copied with the keyboard", async ({ page }) => {
    await page.goto(`${SERVER}/settings?mock=servers`);
    await expect(page.getByText("srv_01jd0000000000000000000001", { exact: true })).toBeVisible();
    await expect(page.getByText("Technical details")).toHaveCount(0);
    await page.getByRole("button", { name: "Copy the server ID" }).focus();
    await expect(page.getByRole("button", { name: "Copy the server ID" })).toBeFocused();
  });
});
