import { expect, type Page, test } from "@playwright/test";

// The heading takes the focus after each navigation (src/lib/focus.ts) and the
// router alone scrolls: to the top of a new page, to a link's hash target, and
// back to where the page was on back and forward.

const FIXED_NOW = new Date("2026-11-23T10:00:00Z");

const LAYOUTS = [
  { name: "desktop", width: 1280, height: 500 },
  { name: "phone", width: 390, height: 700 },
] as const;

const scrollTop = (page: Page) => page.evaluate(() => window.scrollY);

/** Opens a list of twelve servers and scrolls it to a server far down. */
async function openScrolled(page: Page, path: string) {
  await page.clock.setFixedTime(FIXED_NOW);
  await page.goto(path);
  const rows = page.locator("[data-server-row]");
  await expect(rows).toHaveCount(12);
  const row = rows.nth(9);
  await row.scrollIntoViewIfNeeded();
  expect(await scrollTop(page)).toBeGreaterThan(100);
  return row;
}

for (const { name, width, height } of LAYOUTS) {
  test.describe(`${name} layout`, () => {
    test.use({ viewport: { width, height } });

    test("a link from a scrolled list lands at the top, back returns to the place", async ({
      page,
    }) => {
      const row = await openScrolled(page, "/servers?mock=servers-many");
      const link = row.getByRole("link").first();
      const serverName = (await link.textContent()) ?? "";
      const before = await scrollTop(page);
      await link.click();
      await expect(page).toHaveURL(/\/servers\/srv_/);
      const heading = page.locator("main h1");
      await expect(heading).toContainText(serverName);
      await expect(heading).toBeFocused();
      await expect(heading).toBeInViewport({ ratio: 1 });
      expect(await scrollTop(page)).toBe(0);

      await page.goBack();
      await expect(page.locator("main h1")).toHaveText("Servers");
      await expect(page.locator("main h1")).toBeFocused();
      await expect
        .poll(async () => Math.abs((await scrollTop(page)) - before))
        .toBeLessThanOrEqual(2);
    });

    test("a link with a hash still goes to its target", async ({ page }) => {
      const row = await openScrolled(page, "/admin/servers?mock=servers-many");
      await row.getByRole("button", { name: /^Actions for / }).click();
      await page.getByRole("menuitem", { name: "Open admin settings" }).click({ scroll: "none" });
      await expect(page).toHaveURL(/\/settings#server-admin$/);
      // The settings page hands the focus on from the heading to the section.
      await expect(page.locator("#server-admin")).toBeFocused();
      await expect(page.locator("#server-admin")).toBeInViewport();
      expect(await scrollTop(page)).toBeGreaterThan(0);
    });
  });
}
