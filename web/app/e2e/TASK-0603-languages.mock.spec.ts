// TASK-0603 to TASK-0607 (P-BASE-12): the list of 32 languages in the account
// menu, on phones too, and pages in real translations: long words (Bulgarian,
// Finnish, Russian), another word order (Hungarian), no spaces (Japanese, Chinese) and right-to-left (Arabic).
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { openLanguageList } from "./helpers";

const LOBBY = "/servers/srv_01jd0000000000000000000001";

const PAGES = {
  servers: "/servers?mock=servers",
  overview: `${LOBBY}?mock=servers`,
  files: `${LOBBY}/files?mock=servers`,
  backups: `${LOBBY}/backups?mock=servers`,
  preferences: "/account/preferences?mock=servers",
  "sign-in": "/login?mock=fresh",
  nodes: "/admin/nodes?mock=servers",
  security: "/account/security?mock=servers",
};

async function openAccountMenu(page: Page, width: number): Promise<void> {
  if (width < 1024) await page.getByRole("button", { name: "Open navigation" }).click();
  await page.locator("[data-account-block]:visible").click();
  await expect(page.getByRole("menu")).toBeVisible();
}

for (const [width, height] of [
  [1280, 800],
  [390, 844],
  [360, 740],
  [320, 640],
] as const) {
  test(`every language can be reached in the account menu at ${width} px`, async ({ page }) => {
    await page.setViewportSize({ width, height });
    await page.goto("/servers?mock=servers");
    await openAccountMenu(page, width);
    const list = await openLanguageList(page);
    await expect(list.getByRole("menuitemradio")).toHaveCount(32);
    await expectNoHorizontalScroll(page);
    await waitForAnimations(page);
    const box = await list.boundingBox();
    if (box === null) throw new Error("the list has no box");
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(width);
    expect(box.y).toBeGreaterThanOrEqual(0);
    expect(box.y + box.height).toBeLessThanOrEqual(height);

    // The list scrolls to its end, and typing finds a language.
    await page.keyboard.press("End");
    const last = list.getByRole("menuitemradio").last();
    await expect(last).toBeFocused();
    await expect(last).toBeInViewport({ ratio: 1 });
    await page.keyboard.type("sve");
    const swedish = list.getByRole("menuitemradio", { name: /^Svenska/ });
    await expect(swedish).toBeFocused();
    await expect(swedish).toBeInViewport({ ratio: 1 });
    await page.keyboard.press("Enter");
    await expect(page.locator("html")).toHaveAttribute("lang", "sv");
  });
}

for (const locale of ["ar", "bg", "fi", "hu", "ja", "pt-BR", "ru", "zh-CN"]) {
  test.describe(locale, () => {
    test.use({ locale });

    test("the pages have no axe violations and no page scroll", async ({ page }) => {
      test.slow();
      for (const path of Object.values(PAGES)) {
        await page.setViewportSize({ width: 1280, height: 800 });
        await page.goto(path);
        await expect(page.getByRole("heading", { level: 1 }).first()).toBeVisible();
        await expect(page.locator("main [data-slot=skeleton]")).toHaveCount(0);
        await expect(page.locator("html")).toHaveAttribute("lang", locale);
        await expect(page.locator("html")).toHaveAttribute("dir", locale === "ar" ? "rtl" : "ltr");
        await expectNoAxeViolations(page);
        for (const width of [390, 320]) {
          await page.setViewportSize({ width, height: 800 });
          await expectNoHorizontalScroll(page);
        }
      }
    });
  });
}
