// TASK-0288 (page audit P-11): the settings shell of the admin settings, the
// banners and the account tabs. The section nav (scrollspy, focus on the
// target), the one save bar (keyboard, Enter in a field, discard), the live
// banner preview, the identity header, axe in light and dark, and reflow at
// 320 CSS px with German text.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";

const GENERAL = "/admin/settings?mock=servers";

function saveBar(page: Page) {
  return page.getByRole("region", { name: /^(Unsaved changes|Ungespeicherte Änderungen)$/ });
}

/** The links to the sections of a long settings page, as phones show them. */
function sectionNav(page: Page) {
  return page.locator("details", { hasText: "Auf dieser Seite" });
}

test.describe("settings areas", () => {
  // Task: TASK-0305 AC-01
  // Task: TASK-0305 AC-03
  test("a tab opens its area by keyboard, as a deep link, and the guard asks first", async ({
    page,
  }) => {
    await page.goto(GENERAL);
    const nav = page.getByRole("navigation", { name: "Settings sections" });
    await expect(nav.getByRole("link", { name: "General" })).toHaveAttribute(
      "aria-current",
      "page",
    );
    await nav.getByRole("link", { name: "Backups and logs" }).focus();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/#data$/);
    await expect(page.getByRole("region", { name: "Webhooks" })).toBeVisible();
    await expect(nav.getByRole("link", { name: "Backups and logs" })).toHaveAttribute(
      "aria-current",
      "page",
    );
    await expect(page.getByRole("region", { name: "General" })).toHaveCount(0);

    // Unsaved changes: leaving the area asks; dismissing keeps them.
    await page
      .getByRole("textbox", { name: "Keep webhook deliveries for (days)", exact: true })
      .fill("21");
    await expect(saveBar(page)).toContainText("1 unsaved change");
    page.once("dialog", (dialog) => void dialog.dismiss());
    await nav.getByRole("link", { name: "Network and API" }).click();
    await expect(page).toHaveURL(/#data$/);
    await expect(saveBar(page)).toContainText("1 unsaved change");
    page.once("dialog", (dialog) => void dialog.accept());
    await nav.getByRole("link", { name: "Network and API" }).click();
    await expect(page.getByRole("region", { name: "API rate limits" })).toBeVisible();
    await expect(saveBar(page)).toHaveCount(0);

    // An old section link still lands in its area.
    await page.goto("/admin/settings?mock=servers#settings-captcha");
    await expect(page.getByRole("region", { name: "Sign-in protection" })).toBeVisible();
  });
});

test.describe("save bar", () => {
  test("appears on change, saves with Enter in a field and discards", async ({ page }) => {
    await page.goto(GENERAL);
    await expect(saveBar(page)).toHaveCount(0);
    const name = page.getByRole("textbox", { name: "Panel name" });
    await name.fill("Halvo Netzwerk");
    await expect(saveBar(page)).toContainText("1 unsaved change");
    await expect(page.locator('[data-setting="app.name"]')).toHaveAttribute("data-dirty", "true");
    await page.keyboard.press("Enter");
    await expect(page.getByRole("status").filter({ hasText: "Settings saved." })).toBeVisible();
    await expect(saveBar(page)).toHaveCount(0);
    await expect(name).toHaveValue("Halvo Netzwerk");

    const debug = page.getByRole("switch", { name: "Debug logging" });
    await debug.focus();
    await page.keyboard.press("Space");
    await expect(debug).toBeChecked();
    await saveBar(page).getByRole("button", { name: "Discard" }).focus();
    await page.keyboard.press("Enter");
    await expect(debug).not.toBeChecked();
    await expect(debug).toBeFocused();
    await expect(page.getByRole("status").filter({ hasText: "Changes discarded." })).toBeVisible();
  });

  test("never hides the focused field behind the bar", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 700 });
    await page.goto(GENERAL);
    await page.getByRole("textbox", { name: "Panel name" }).fill("Halvo 2");
    // Tab through the page: every focused control stays above the bar.
    const bar = saveBar(page);
    for (let step = 0; step < 25; step += 1) {
      await page.keyboard.press("Tab");
      if ((await bar.locator(":focus").count()) > 0) continue;
      // Task: TASK-0305 AC-03
      // The shorter area page lets Tab leave the document; then nothing is focused.
      const box = await page.evaluate(() => {
        const element = document.activeElement;
        if (element === null || element === document.body) return null;
        const rect = element.getBoundingClientRect();
        return { y: rect.y, height: rect.height };
      });
      const barBox = await bar.boundingBox();
      if (box === null || barBox === null) continue;
      expect(box.y + box.height, `step ${step}`).toBeLessThanOrEqual(barBox.y + 1);
    }
  });
});

test.describe("banner preview", () => {
  test("shows the banner in its severity while it is edited", async ({ page }) => {
    await page.goto("/admin/settings/banners?mock=notifications");
    const first = page.locator("[data-admin-banner]").first();
    const preview = first.locator("[data-banner-preview]");
    await first.getByLabel("Severity").selectOption("critical");
    await expect(preview).toHaveAttribute("data-banner-preview", "critical");
    await first.locator("textarea[lang=en]").fill("Maintenance tonight from 22:00.");
    await expect(preview).toContainText("Maintenance tonight from 22:00.");
    await expect(saveBar(page)).toContainText("1 unsaved change");
  });
});

const states: { name: string; open: (page: Page) => Promise<void> }[] = [
  {
    name: "general settings with the save bar",
    open: async (page) => {
      await page.goto(GENERAL);
      await page.getByRole("textbox", { name: "Panel name" }).fill("Halvo Netzwerk");
      await expect(saveBar(page)).toBeVisible();
    },
  },
  {
    name: "banners with the preview",
    open: async (page) => {
      await page.goto("/admin/settings/banners?mock=notifications");
      await page
        .locator("[data-admin-banner]")
        .first()
        .getByLabel("Severity")
        .selectOption("warning");
      await expect(page.locator("[data-banner-preview=warning]").first()).toBeVisible();
    },
  },
  {
    name: "account profile with the identity header",
    open: async (page) => {
      await page.goto("/account?mock=servers");
      await expect(page.locator("[data-account-identity]")).toContainText("Root admin");
    },
  },
  {
    name: "account security",
    open: async (page) => {
      await page.goto("/account/security?mock=servers");
      // Task: TASK-0305 AC-03
      await expect(page.locator("[data-account-columns]")).toBeVisible();
    },
  },
];

for (const colorScheme of ["light", "dark"] as const) {
  for (const state of states) {
    test(`axe: ${state.name} (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await state.open(page);
      await expectNoAxeViolations(page);
    });
  }
}

test.describe("reflow at 320 CSS px with German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  for (const path of [
    "/admin/settings?mock=servers",
    "/admin/settings/mail?mock=servers",
    "/admin/settings/banners?mock=notifications",
    "/account?mock=servers",
    "/account/preferences?mock=servers",
    "/account/security?mock=servers",
  ]) {
    test(`no horizontal scroll on ${path}`, async ({ page }) => {
      await page.goto(path);
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await expect(page.locator('main [aria-busy="true"]')).toHaveCount(0);
      // These pages lead to their areas with tabs; only the settings of a node
      // have the section nav (the next test).
      await expect(sectionNav(page)).toHaveCount(0);
      await expectNoHorizontalScroll(page);
    });
  }

  // Task: TASK-0757 AC-03
  test("no horizontal scroll with the section nav of a node open", async ({ page }) => {
    await page.goto("/admin/nodes/node_01jd0000000000000000000001?tab=settings&mock=servers");
    // The section nav folds into one disclosure on phones.
    const nav = sectionNav(page);
    await nav.locator("summary").click();
    await expect(
      nav.getByRole("navigation", { name: "Einstellungen dieses Knotens" }),
    ).toBeVisible();
    await expect(page.locator('main [aria-busy="true"]')).toHaveCount(0);
    await expectNoHorizontalScroll(page);
  });

  test("the save bar wraps and stays usable", async ({ page }) => {
    await page.goto("/account/preferences?mock=servers");
    await page.getByRole("radio", { name: "Leiste oben" }).check();
    const bar = saveBar(page);
    await expect(bar).toContainText("1 ungespeicherte Änderung");
    await expect(bar.getByRole("button", { name: "Speichern" })).toBeInViewport();
    await expectNoHorizontalScroll(page);
  });
});
