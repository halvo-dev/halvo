// SPEC-0013 D35, AC-10 (TASK-0572): the Hytale sign-in notice and dialog for
// the owner, the notice alone for an admin looking at a tenant's server
// (T-E02) — keyboard, axe in light and dark, reflow at 320 CSS px with English
// and German text.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { expectNoTruncation } from "./layout";

const LOBBY = "/servers/srv_01jd0000000000000000000001";
const CODE = "KXRT-7Q2M";
const DIALOG = '[data-feature-dialog="hytale_oauth"]';

const notice = (page: Page) => page.locator('[data-feature="hytale_oauth"]');

async function openNotice(page: Page, scenario: "hytale" | "hytale-viewer") {
  await page.goto(`${LOBBY}?mock=${scenario}`);
  await expect(notice(page)).toBeVisible();
}

async function openDialog(page: Page, review = "Review") {
  await openNotice(page, "hytale");
  await notice(page).getByRole("button", { name: review }).focus();
  await page.keyboard.press("Enter");
  await expect(page.locator(DIALOG)).toBeVisible();
}

// Task: TASK-0572 AC-01
// AC: SPEC-0013 AC-10
test("the owner copies the code and opens the constant page with the keyboard", async ({
  page,
  context,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  // The page is never loaded from the internet in a test.
  const requested: { url: string; referer: string | undefined }[] = [];
  await context.route("https://oauth.accounts.hytale.com/**", async (route) => {
    requested.push({ url: route.request().url(), referer: route.request().headers().referer });
    await route.fulfill({ contentType: "text/html", body: "<title>Hytale</title>" });
  });
  await openDialog(page);
  const dialog = page.locator(DIALOG);
  await expect(dialog.locator("[data-user-code]")).toHaveText(CODE);
  await dialog.getByRole("button", { name: "Copy code" }).focus();
  await page.keyboard.press("Enter");
  await expect(dialog.getByText("Copied")).toBeVisible();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(CODE);

  const link = dialog.getByRole("link", { name: "Open the Hytale page (opens in a new tab)" });
  await link.focus();
  const popup = context.waitForEvent("page");
  await page.keyboard.press("Enter");
  const opened = await popup;
  await opened.waitForURL(/oauth\.accounts\.hytale\.com/);
  expect(await opened.evaluate(() => window.opener)).toBeNull();
  expect(requested).toEqual([
    {
      url: `https://oauth.accounts.hytale.com/oauth2/device/verify?user_code=${CODE}`,
      referer: undefined,
    },
  ]);
  await opened.close();

  // The dialog stays until "Later"; focus returns to the notice.
  await dialog.getByRole("button", { name: "Later" }).focus();
  await page.keyboard.press("Enter");
  await expect(dialog).toBeHidden();
  await expect(notice(page).getByRole("button", { name: "Review" })).toBeFocused();
});

// Task: TASK-0572 AC-01
// AC: SPEC-0013 AC-10
test("an admin on a tenant's server gets the notice without code and button", async ({ page }) => {
  await openNotice(page, "hytale-viewer");
  await expect(notice(page)).toContainText("waiting for its operator to sign in to Hytale");
  await expect(notice(page).getByRole("button")).toHaveCount(1);
  await expect(notice(page).getByRole("link")).toHaveCount(0);
  await expect(notice(page)).not.toContainText(CODE);
});

const states: { name: string; open: (page: Page, review?: string) => Promise<void> }[] = [
  { name: "the owner's dialog", open: openDialog },
  { name: "the owner's notice", open: (page) => openNotice(page, "hytale") },
  { name: "the viewer's notice", open: (page) => openNotice(page, "hytale-viewer") },
];

for (const colorScheme of ["light", "dark"] as const) {
  for (const state of states) {
    // AC: SPEC-0013 AC-10
    test(`axe: ${state.name} (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await state.open(page);
      await expectNoAxeViolations(page);
    });
  }
}

for (const [locale, review] of [
  ["en-US", "Review"],
  ["de-DE", "Prüfen"],
] as const) {
  test.describe(`reflow at 320 CSS px (${locale})`, () => {
    test.use({ viewport: { width: 320, height: 640 }, locale });
    for (const state of states) {
      // AC: SPEC-0013 AC-10
      test(`320 px: ${state.name}`, async ({ page }) => {
        await state.open(page, review);
        await expectNoHorizontalScroll(page);
        await expectNoTruncation(page);
      });
    }
  });
}
