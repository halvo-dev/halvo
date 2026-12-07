// SPEC-0013 AC-06 (TASK-0125 AC 1 and 2; D13, D14, D16, D30(4), D31): the
// notification center, the banners (admin and system, the critical ones not
// dismissible, mail_delivery_paused) and the admin banner editor in the mock
// build — keyboard only, axe in light and dark, reflow at 320 CSS px, no
// truncated text under the pseudo-locale (project mock-en-XA), and the
// account's language and time zone over the browser's.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { pressButton } from "./helpers";
import { expectNoTruncation, isPseudoLocale, uiPart, uiText } from "./layout";

const BELL = "[data-notification-bell]";

async function openCenter(page: Page) {
  const bell = page.locator(BELL);
  await bell.focus();
  await page.keyboard.press("Enter");
  const panel = page.locator("[data-notification-center]");
  await expect(panel).toBeVisible();
  return panel;
}

test.describe("notification center", () => {
  // AC: SPEC-0013 AC-06
  test("unread count, older pages, open marks read, mark all as read", async ({
    page,
  }, testInfo) => {
    const text = uiText(testInfo);
    await page.goto("/servers?mock=notifications");
    await expect(page.locator(BELL)).toHaveAttribute("data-unread", "4");
    const panel = await openCenter(page);
    await expect(panel.locator("[data-notification]")).toHaveCount(20);
    await pressButton(page, text("Load older notifications"));
    await expect(panel.locator("[data-notification]")).toHaveCount(25);
    // The focus moves to the first older one. It has settled once it is there:
    // before, the popup could take it back one frame after the "Load older"
    // button went away, so Enter below opened nothing (TASK-0239).
    await expect(panel.locator("[data-notification]").nth(20).getByRole("button")).toBeFocused();
    // The newest one (a failed backup of Lobby) links to the backups page.
    const first = panel.locator("[data-notification]").first();
    await expect(first).toHaveAttribute("data-unread", "true");
    await first.getByRole("button").focus();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/\/servers\/srv_01jd0000000000000000000001\/backups/);
    // The new page's heading takes focus after the navigation (lib/focus.ts).
    await expect(page.getByRole("heading", { level: 1 })).toBeFocused();
    await expect(page.locator(BELL)).toHaveAttribute("data-unread", "3");
    await openCenter(page);
    await pressButton(page, text("Mark all as read"));
    await expect(page.locator(BELL)).toHaveAttribute("data-unread", "0");
    await page.keyboard.press("Escape");
    await expect(page.locator("[data-notification-center]")).toBeHidden();
    await expect(page.locator(BELL)).toBeFocused();
  });

  // AC: SPEC-0013 AC-06
  test("an empty center", async ({ page }, testInfo) => {
    const text = uiText(testInfo);
    await page.goto("/servers?mock=servers");
    const panel = await openCenter(page);
    await expect(panel.getByText(text("No notifications yet."))).toBeVisible();
  });
});

test.describe("banners", () => {
  // AC: SPEC-0013 AC-06
  test("system and admin banners; only non-critical ones can be dismissed", async ({
    page,
  }, testInfo) => {
    const part = uiPart(testInfo);
    await page.goto("/servers?mock=notifications");
    const banners = page.locator("[data-banner-id]");
    await expect(banners).toHaveCount(4);
    // Critical first: the node guard failure and the admin's payment notice.
    await expect(banners.nth(0)).toHaveAttribute("data-severity", "critical");
    await expect(banners.nth(1)).toHaveAttribute("data-severity", "critical");
    for (const index of [0, 1]) {
      await expect(banners.nth(index).getByRole("button")).toHaveCount(0);
    }
    // D30(4): paused mail delivery, for admins, with a link to the mail settings.
    const mail = page.locator('[data-banner-kind="mail_delivery_paused"]');
    await expect(mail).toContainText(part("Mail delivery is paused after repeated failures."));
    await expect(mail.getByRole("link")).toHaveAttribute("href", "/admin/settings/mail");
    // The info banner is dismissed with the keyboard and stays away.
    const info = page.locator('[data-severity="info"]');
    await info.getByRole("button").focus();
    await page.keyboard.press("Enter");
    await expect(info).toHaveCount(0);
    await page.goto("/admin");
    await expect(page.locator("[data-banner-id]")).toHaveCount(3);
    await expect(page.locator('[data-severity="info"]')).toHaveCount(0);
  });

  // AC: SPEC-0013 AC-06
  test("the admin banner editor validates and saves", async ({ page }, testInfo) => {
    const text = uiText(testInfo);
    await page.goto("/admin/settings/banners?mock=notifications");
    await expect(page.locator("[data-admin-banner]")).toHaveCount(2);
    // "Add" focuses the new banner's English text (review L4).
    await pressButton(page, text("Add a banner"));
    await expect(page.locator("[data-admin-banner]")).toHaveCount(3);
    await expect(
      page.locator("[data-admin-banner]").nth(2).locator("textarea[lang=en]"),
    ).toBeFocused();
    // Another one, removed again: focus goes to the banner before it ("Remove banner 3").
    await pressButton(page, text("Add a banner"));
    await expect(page.locator("[data-admin-banner]")).toHaveCount(4);
    await pressButton(page, text("Remove banner 4"));
    await expect(page.locator("[data-admin-banner]")).toHaveCount(3);
    await expect(page.getByRole("button", { name: text("Remove banner 3") })).toBeFocused();
    await pressButton(page, text("Save banners"));
    // Both texts of the new banner are required; focus moves to the first.
    const third = page.locator("[data-admin-banner]").nth(2);
    const english = third.locator("textarea[lang=en]");
    await expect(english).toBeFocused();
    await expect(english).toHaveAttribute("aria-invalid", "true");
    await page.keyboard.type("The panel moves to a new address next week.");
    await third.locator("textarea[lang=de]").focus();
    await page.keyboard.type("Das Panel zieht nächste Woche auf eine neue Adresse um.");
    await pressButton(page, text("Save banners"));
    await expect(page.getByText(text("The banners were saved."))).toBeVisible();
    await expect(page.locator("[data-banner-id]")).toHaveCount(5);
  });
});

test.describe("language and time zone of the account (D16)", () => {
  // The browser is in New York; the mock account is in Europe/Berlin.
  test.use({ timezoneId: "America/New_York" });

  // AC: SPEC-0013 AC-06
  test("dates use the account's time zone, not the browser's", async ({ page }, testInfo) => {
    test.skip(isPseudoLocale(testInfo), "the date format is checked in English");
    await page.goto("/servers?mock=notifications");
    const panel = await openCenter(page);
    // 2026-11-25T12:00:00Z is 13:00 in Berlin (07:00 in New York).
    await expect(panel.locator("[data-notification]").first()).toContainText("1:00:00 PM");
    await expect(panel.locator("[data-notification]").first()).not.toContainText("7:00:00 AM");
  });

  // AC: SPEC-0013 AC-06
  test("signed in, the account's language wins over the stored choice", async ({
    page,
  }, testInfo) => {
    test.skip(isPseudoLocale(testInfo), "checks the English account language");
    await page.addInitScript(() => window.localStorage.setItem("halvo.locale", "de"));
    await page.goto("/servers?mock=notifications");
    await expect(page.locator("html")).toHaveAttribute("lang", "en");
    await expect(page.getByRole("heading", { level: 1, name: "Servers" })).toBeVisible();
  });
});

interface State {
  name: string;
  open: (page: Page) => Promise<void>;
}

const states: State[] = [
  {
    name: "banners above the server list",
    open: async (page) => {
      await page.goto("/servers?mock=notifications");
      await expect(page.locator("[data-banner-id]")).toHaveCount(4);
    },
  },
  {
    name: "the open notification center",
    open: async (page) => {
      await page.goto("/servers?mock=notifications");
      const panel = await openCenter(page);
      await expect(panel.locator("[data-notification]")).toHaveCount(20);
    },
  },
  {
    name: "the admin banner editor",
    open: async (page) => {
      await page.goto("/admin/settings/banners?mock=notifications");
      await expect(page.locator("[data-admin-banner]")).toHaveCount(2);
    },
  },
];

for (const colorScheme of ["light", "dark"] as const) {
  for (const state of states) {
    // AC: SPEC-0013 AC-06
    test(`axe: ${state.name} (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await state.open(page);
      await expectNoAxeViolations(page);
    });
  }
}

test.describe("reflow at 320 CSS px", () => {
  test.use({ viewport: { width: 320, height: 640 } });
  for (const state of states) {
    // AC: SPEC-0013 AC-06
    test(`320 px: ${state.name}`, async ({ page }) => {
      await state.open(page);
      await expectNoHorizontalScroll(page);
      await expectNoTruncation(page);
    });
  }
});

test.describe("reflow at 320 CSS px with German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });
  for (const state of states) {
    // AC: SPEC-0013 AC-06
    test(`320 px German: ${state.name}`, async ({ page }, testInfo) => {
      test.skip(testInfo.project.name !== "mock", "German runs once, in the mock project");
      await state.open(page);
      await expectNoHorizontalScroll(page);
      await expectNoTruncation(page);
    });
  }
});
