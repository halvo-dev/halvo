// Keyboard, focus and touch behaviour of the shared parts (Alpenglow round 2).
import { expect, type Page, test } from "@playwright/test";

const SERVER = "/servers/srv_01jd0000000000000000000001";

test.describe("dialog actions on a phone", () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true });

  const order = (page: Page, slot: string) =>
    page.locator(`[data-slot=${slot}]`).evaluate((footer) => {
      const actions = [...footer.querySelectorAll<HTMLElement>("button, a")].map((element) => {
        const { x, y, height } = element.getBoundingClientRect();
        return { name: element.textContent, x, y, height };
      });
      const seen = [...actions].sort((a, b) => a.y - b.y || a.x - b.x);
      return {
        markup: actions.map((action) => action.name),
        screen: seen.map((action) => action.name),
        lowest: Math.min(...actions.map((action) => action.height)),
      };
    });

  // WCAG 2.4.3: the Tab order is the markup's, so the screen has to follow it.
  for (const { slot, path, open } of [
    { slot: "dialog-footer", path: `${SERVER}/databases`, open: "Create database" },
    { slot: "side-sheet-footer", path: `${SERVER}/schedules`, open: "Create schedule" },
    { slot: "dialog-footer", path: "/account/security", open: "Remove authenticator app" },
  ]) {
    test(`${open}: the actions stand in their Tab order`, async ({ page }) => {
      await page.goto(`${path}?mock=servers`);
      await page.getByRole("main").getByRole("button", { name: open }).first().click();
      await expect(page.locator(`[data-slot=${slot}]`)).toBeVisible();
      const { markup, screen, lowest } = await order(page, slot);
      expect(markup.length).toBeGreaterThan(1);
      expect(screen).toEqual(markup);
      expect(lowest).toBeGreaterThanOrEqual(44);
    });
  }
});
