import { expect, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "../../../web/app/e2e/axe";
import { routes } from "./routes";

for (const route of routes) {
  test(`release route: ${route}`, async ({ page }) => {
    await page.goto(route);
    await expect(page.getByRole("main")).toBeVisible();
    await expectNoAxeViolations(page);
    await page.setViewportSize({ width: 320, height: 640 });
    await expectNoHorizontalScroll(page);
    await page.keyboard.press("Tab");
    await expect(page.locator(":focus")).toBeVisible();
  });
}
