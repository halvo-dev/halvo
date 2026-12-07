// TASK-0480 (WCAG 2.4.7): places that hide the default outline draw a solid
// focus-visible outline (focus-visible:outline-solid), in both themes. The
// source guard is src/test/focus-outline.test.ts; this probes three of them.
import { expect, type Locator, type Page, test } from "@playwright/test";

/** Focus by keyboard: the previous stop, then Tab, so :focus-visible applies. */
async function keyboardFocus(page: Page, target: Locator) {
  await expect(target).toBeVisible();
  await target.evaluate((element) => {
    const stops = [
      ...document.querySelectorAll<HTMLElement>(
        'a[href], button, input, select, textarea, summary, [tabindex]:not([tabindex="-1"])',
      ),
    ].filter((stop) => !stop.hasAttribute("disabled") && stop.getClientRects().length > 0);
    const index = stops.indexOf(element as HTMLElement);
    stops[index - 1]?.focus();
  });
  await page.keyboard.press("Tab");
  await expect(target).toBeFocused();
  expect(await target.evaluate((element) => element.matches(":focus-visible"))).toBe(true);
}

const PLACES = [
  {
    name: "admin log viewport",
    path: "/admin/logs?mock=servers",
    target: (page: Page) => page.getByRole("region", { name: "Log lines" }),
  },
  {
    name: "settings switch",
    path: "/account/preferences?mock=servers",
    target: (page: Page) => page.getByRole("switch", { name: "Email me when my sign-in changes" }),
  },
  {
    name: "API key list summary",
    path: "/account/api-keys?mock=servers",
    target: (page: Page) => page.locator("button.decoration-dotted").first(),
  },
] as const;

for (const colorScheme of ["dark", "light"] as const) {
  for (const place of PLACES) {
    test(`${place.name} shows a solid focus outline in ${colorScheme}`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await page.goto(place.path);
      const target = place.target(page);
      await keyboardFocus(page, target);
      await expect(target).toHaveCSS("outline-style", "solid");
      await expect(target).toHaveCSS("outline-width", "2px");
    });
  }
}
