// The re-authentication dialog by keyboard: it always starts in the field that
// answers it, arrow keys stay in the choice of methods, and Tab follows what
// the screen shows (WCAG 2.4.3, 2.4.7).
import { expect, type Locator, type Page, test } from "@playwright/test";

const METHODS = [
  "Password",
  "Code from your authenticator app",
  "Passkey",
  "Recovery code",
  "Code by email",
  "Sign in again with Firmen-Login",
] as const;

async function open(page: Page): Promise<Locator> {
  await page.getByRole("button", { name: "Create new codes" }).focus();
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("dialog", { name: "Confirm it is you" });
  await expect(dialog.getByRole("radio").first()).toBeVisible();
  return dialog;
}

test("starts in the password field, on the first and on a later opening", async ({ page }) => {
  await page.goto("/account/security?mock=servers");
  for (let round = 0; round < 2; round += 1) {
    const dialog = await open(page);
    await expect(dialog.locator("input[type=password]")).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
  }
});

test("arrow keys go through every method and stay in the choice", async ({ page }) => {
  await page.goto("/account/security?mock=servers");
  const dialog = await open(page);
  await dialog.getByRole("radio", { name: METHODS[0], exact: true }).focus();
  for (const name of [...METHODS.slice(1), METHODS[0]]) {
    await page.keyboard.press("ArrowDown");
    const radio = dialog.getByRole("radio", { name, exact: true });
    await expect(radio).toBeChecked();
    await expect(radio).toBeFocused();
  }
});

for (const width of [320, 390, 1280]) {
  test(`Tab follows the screen at ${width} px, for every method`, async ({ page }) => {
    await page.setViewportSize({ width, height: 844 });
    await page.goto("/account/security?mock=servers");
    const dialog = await open(page);
    for (const name of METHODS) {
      const radio = dialog.getByRole("radio", { name, exact: true });
      await radio.focus();
      await page.keyboard.press("Space");
      await expect(radio).toBeChecked();
      const places: { x: number; y: number; bottom: number }[] = [];
      // From the choice to the last button: the field, if there is one, Cancel, the action.
      const stops = await dialog.evaluate(
        (element) =>
          [
            ...element.querySelectorAll(
              "input:not([type=radio]), [data-slot=dialog-footer] :is(a, button)",
            ),
          ].length,
      );
      expect(stops).toBeGreaterThanOrEqual(2);
      for (let step = 0; step < stops; step += 1) {
        await page.keyboard.press("Tab");
        places.push(
          await page.evaluate(() => {
            const { x, y, bottom } = (
              document.activeElement as HTMLElement
            ).getBoundingClientRect();
            return { x, y, bottom };
          }),
        );
      }
      for (const [index, place] of places.slice(1).entries()) {
        const last = places[index] ?? place;
        const below = place.y >= last.bottom;
        const beside = place.x > last.x && place.y < last.bottom;
        expect(below || beside, `${name}: stop ${index + 2} comes after stop ${index + 1}`).toBe(
          true,
        );
      }
    }
  });
}
