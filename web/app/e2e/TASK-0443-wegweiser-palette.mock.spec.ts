import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";

// TASK-0443: the Wegweiser palette (Ctrl/⌘ K) in the mock build, after the
// wow mockup 05 "Wegweiser-Palette" (2026-12-05 design archive): dark and light,
// 1440/390/320 px, keyboard only, reduced motion. Screenshots of the mockup's
// states land in the test output (`palette-*.png`).

const VIEWPORTS = [
  { name: "1440", width: 1440, height: 900, phone: false },
  { name: "390", width: 390, height: 844, phone: true },
  { name: "320", width: 320, height: 640, phone: true },
] as const;

async function openServers(page: Page) {
  await page.goto("/servers?mock=servers");
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
}

function palette(page: Page) {
  return page.getByRole("dialog", { name: "Jump to" });
}

function input(page: Page) {
  return palette(page).getByRole("combobox", { name: "Server, page or action" });
}

for (const colorScheme of ["dark", "light"] as const) {
  for (const viewport of VIEWPORTS) {
    // Task: TASK-0443 AC-01
    // Task: TASK-0443 AC-02
    // Task: TASK-0443 AC-04
    test(`palette ${colorScheme} ${viewport.name}`, async ({ page }, testInfo) => {
      await page.setViewportSize({ width: viewport.width, height: viewport.height });
      await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
      await openServers(page);
      const trigger = page.getByRole("button", { name: "Jump to …" });
      await expect(trigger).toBeVisible();
      await expect(trigger).toHaveAttribute("aria-keyshortcuts", "Control+K Meta+K");
      // The trigger shows its shortcut on wide screens and is an icon on phones.
      await expect(trigger.locator("kbd")).toBeVisible({ visible: !viewport.phone });

      await trigger.click();
      await expect(palette(page)).toBeVisible();
      await expect(input(page)).toBeFocused();
      await waitForAnimations(page);
      const box = await palette(page).boundingBox();
      if (box === null) throw new Error("palette not laid out");
      if (viewport.phone) {
        // AC-04: a full-height sheet.
        expect(box.y).toBe(0);
        expect(Math.round(box.height)).toBe(viewport.height);
        expect(Math.round(box.width)).toBe(viewport.width);
      } else {
        // The mockup: 640 px wide, under the header.
        expect(Math.round(box.width)).toBe(640);
        expect(box.y).toBe(88);
      }
      await page.screenshot({
        path: testInfo.outputPath(`palette-empty-${colorScheme}-${viewport.name}.png`),
      });

      await input(page).fill("Lobby con");
      const first = palette(page).getByRole("option").first();
      await expect(first).toHaveAccessibleName(/^Lobby › Console/);
      await expect(input(page)).toHaveAttribute(
        "aria-activedescendant",
        (await first.getAttribute("id")) ?? "",
      );
      await expect(
        palette(page)
          .getByRole("status")
          .filter({ hasText: /^\d+ results$/ }),
      ).toHaveCount(1);
      await expectNoHorizontalScroll(page);
      await expectNoAxeViolations(page);
      await page.screenshot({
        path: testInfo.outputPath(`palette-search-${colorScheme}-${viewport.name}.png`),
      });

      await input(page).fill("lob sto");
      await expect(
        palette(page).getByRole("option", { name: /^Stop Lobby\s*,\s*with confirmation$/ }),
      ).toBeVisible();
      await page.screenshot({
        path: testInfo.outputPath(`palette-danger-${colorScheme}-${viewport.name}.png`),
      });

      await input(page).fill("minecraft");
      await expect(palette(page).getByText("No results for “minecraft”")).toBeVisible();
      await expectNoAxeViolations(page);
      await page.screenshot({
        path: testInfo.outputPath(`palette-none-${colorScheme}-${viewport.name}.png`),
      });

      // Escape closes; the focus goes back to the trigger.
      await page.keyboard.press("Escape");
      await expect(palette(page)).toBeHidden();
      await expect(trigger).toBeFocused();
    });
  }
}

// Task: TASK-0443 AC-01
// Task: TASK-0443 AC-02
test("keyboard only: Ctrl+K, arrows, Enter, recent first", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await openServers(page);
  await page.keyboard.press("Control+k");
  await expect(palette(page)).toBeVisible();
  await expect(input(page)).toBeFocused();
  await page.keyboard.type("Lobby con");
  const options = palette(page).getByRole("option");
  const first = options.first();
  const firstId = (await first.getAttribute("id")) ?? "";
  await expect(input(page)).toHaveAttribute("aria-activedescendant", firstId);
  await page.keyboard.press("ArrowDown");
  await expect(input(page)).not.toHaveAttribute("aria-activedescendant", firstId);
  await page.keyboard.press("ArrowUp");
  await expect(input(page)).toHaveAttribute("aria-activedescendant", firstId);
  await page.keyboard.press("Enter");
  await expect(palette(page)).toBeHidden();
  await expect(page).toHaveURL(/\/servers\/srv_[a-z0-9]+(\?|$)/);
  // The page heading takes the focus after the navigation.
  await expect(page.getByRole("heading", { level: 1 })).toBeFocused();

  // Opened again with nothing typed: the recent target comes first.
  await page.keyboard.press("Control+k");
  await expect(palette(page)).toBeVisible();
  const recent = palette(page).getByRole("group", { name: "Recent" });
  await expect(recent.getByRole("option").first()).toHaveAccessibleName(/^Lobby › Console/);
  await page.keyboard.press("Control+k");
  await expect(palette(page)).toBeHidden();

  // Review B1: after that navigation, a dismissal still returns the focus.
  const trigger = page.getByRole("button", { name: "Jump to …" });
  await trigger.click();
  await expect(palette(page)).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(palette(page)).toBeHidden();
  await expect(trigger).toBeFocused();

  // Review B2: Ctrl+K inside the console command field stays with the console.
  const command = page.getByRole("textbox", { name: "Console command" });
  await expect(command).toBeEnabled();
  await command.fill("say keep editing");
  await command.focus();
  await page.keyboard.press("Control+k");
  await page.waitForTimeout(200);
  await expect(palette(page)).toBeHidden();
  await expect(command).toBeFocused();
  await expect(command).toHaveValue("say keep editing");
});

// Task: TASK-0443 AC-02
test("reduced motion: the palette opens without animation", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.emulateMedia({ reducedMotion: "reduce" });
  await openServers(page);
  await page.keyboard.press("Control+k");
  await expect(palette(page)).toBeVisible();
  // Reduced motion shortens every animation and transition to 0.01 ms
  // (styles.css), so nothing visibly moves. A slow runner can still catch
  // such an instant transition in the same frame; count only real motion.
  const moving = await palette(page).evaluate((element) =>
    element
      .getAnimations({ subtree: true })
      .map((animation) => Number(animation.effect?.getComputedTiming().duration ?? 0))
      .filter((duration) => duration > 1),
  );
  expect(moving).toEqual([]);
});
