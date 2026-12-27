// TASK-0189 review R1/D58: repeatable keyboard and WCAG checks for re-pointing.
import { expect, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { pressButton } from "./helpers";

const NODE = "/admin/nodes/node_01jd0000000000000000000001?tab=settings&mock=servers";
const prepare =
  /Prepare re-point and re-pin command|Befehl für neue Adresse und Zertifikatbindung vorbereiten/;

for (const colorScheme of ["light", "dark"] as const) {
  test(`re-point flow: axe and keyboard (${colorScheme})`, async ({ page }) => {
    await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
    await page.goto(NODE);
    const button = page.getByRole("button", { name: prepare });
    await expect(button).toBeVisible();
    await expectNoAxeViolations(page);
    await button.focus();
    await page.keyboard.press("Enter");
    const panel = page.getByRole("region", { name: "Enroll node-1" });
    await expect(panel.getByRole("heading", { name: "Enroll node-1" })).toBeFocused();
    await expect(panel.getByTestId("enrollment-command")).toContainText("halvod enroll --force");
    await expectNoAxeViolations(page);
    // The node of the mock connects after a few polls, which can come before the
    // end of the axe run: the same button then says Done.
    await pressButton(page, /^(Close|Done)$/);
    await expect(button).toBeFocused();
    await expect(panel).toBeHidden();
  });
}

test.describe("German reflow", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });
  test("keeps long copy and the re-point command within 320 CSS pixels", async ({ page }) => {
    await page.goto(NODE);
    const button = page.getByRole("button", { name: prepare });
    await expect(button).toBeVisible();
    await expectNoHorizontalScroll(page);
    await button.click();
    await expect(page.getByTestId("enrollment-command")).toContainText("--force");
    await expectNoHorizontalScroll(page);
    await expectNoAxeViolations(page);
  });
});
