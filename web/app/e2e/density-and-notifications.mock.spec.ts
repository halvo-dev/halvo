// TASK-0305: the density pass (docs/design/density-and-layout.md) on the
// dashboard, the account tabs, the admin settings, the notification center,
// the setup wizard and the sudo dialog. Viewport budget at 1280×800, focus
// (not obscured by the sticky header, back to the trigger), reflow at 320 CSS
// px and 200 % zoom, reduced motion, axe in light and dark, and no truncated
// text under the pseudo-locale (the file name puts it into mock-en-XA too).
import { expect, type Page, test } from "@playwright/test";
import {
  expectNoAxeViolations,
  expectNoAxeViolationsWithOpenMenu,
  expectNoHorizontalScroll,
} from "./axe";
import { expectNoTruncation, isPseudoLocale, uiText } from "./layout";

const BELL = "[data-notification-bell]";

/** The bottom edge of the sticky app header (0 on pages without it). */
async function headerBottom(page: Page): Promise<number> {
  return page.evaluate(() => {
    const header = document.querySelector("header");
    return header === null ? 0 : header.getBoundingClientRect().bottom;
  });
}

async function top(page: Page, selector: string): Promise<number> {
  const box = await page.locator(selector).first().boundingBox();
  expect(box, selector).not.toBeNull();
  return box?.y ?? Number.POSITIVE_INFINITY;
}

test.describe("viewport budget at 1280×800 (rule 1)", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  // Task: TASK-0305 AC-01
  // Alpenglow: the banner's counts, the notices and the usage come first; the
  // servers, health, users and the server states follow below them.
  test("the dashboard answers how things are without scrolling", async ({ page }, testInfo) => {
    const text = uiText(testInfo);
    await page.goto("/admin?mock=servers");
    await expect(page.locator("[data-usage-history]")).toBeVisible();
    for (const selector of [
      "[data-widget=servers-count]",
      "[data-widget=nodes-count]",
      "[data-incident]",
      "[data-hint=health-checks]",
      "[data-hint=admins-without-mfa]",
      "[data-history-readout]",
      "[data-activity-event]",
    ]) {
      expect(await top(page, selector), selector).toBeLessThan(800);
    }
    // The states stand in the head of the servers, everything else below them.
    const servers = await top(page, "[data-server-row]");
    await expect(page.locator("[data-widget=servers]")).toBeVisible();
    expect(await top(page, "[data-widget=servers]")).toBeLessThan(servers);
    for (const selector of ["[data-widget=health]", "[data-widget=users]", "[data-widget=nodes]"]) {
      await expect(page.locator(selector)).toBeVisible();
      expect(await top(page, selector), selector).toBeGreaterThan(servers);
    }
    // The node table is one click away (rule 5).
    const nodes = page.getByRole("button", { name: text("Show the nodes as a table") });
    const table = page.getByRole("table", { name: text("Nodes") });
    await expect(table).toBeHidden();
    await nodes.click();
    await expect(table).toBeVisible();
  });

  // Task: TASK-0305 AC-01
  test("the setup code form is on the first screen", async ({ page }, testInfo) => {
    // The pseudo-locale's 40 % longer copy is a reflow check, not the budget.
    test.skip(isPseudoLocale(testInfo), "budget is measured with real copy");
    await page.goto("/setup?mock=setup");
    const submit = page.locator("form button[type=submit]").first();
    await expect(submit).toBeVisible();
    const box = await submit.boundingBox();
    expect((box?.y ?? 0) + (box?.height ?? 0)).toBeLessThanOrEqual(800);
  });

  // Task: TASK-0305 AC-01
  for (const path of ["/account", "/account/security", "/account/preferences"]) {
    test(`the sections of ${path} sit in two columns`, async ({ page }) => {
      await page.goto(`${path}?mock=servers`);
      const columns = page.locator("[data-account-columns] > div");
      await expect(columns).toHaveCount(2);
      const first = await columns.nth(0).boundingBox();
      const second = await columns.nth(1).boundingBox();
      expect(second?.x ?? 0).toBeGreaterThan((first?.x ?? 0) + (first?.width ?? 0));
      expect(Math.abs((second?.y ?? 0) - (first?.y ?? 0))).toBeLessThan(2);
    });
  }
});

test.describe("notification center", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  // Task: TASK-0305 AC-01
  // Task: TASK-0305 AC-03
  test("opens under the bell with a capped height and gives the focus back", async ({ page }) => {
    await page.goto("/servers?mock=notifications");
    const bell = page.locator(BELL);
    await bell.focus();
    await page.keyboard.press("Enter");
    const panel = page.locator("[data-notification-center]");
    await expect(panel).toBeVisible();
    const bellBox = await bell.boundingBox();
    const box = await panel.boundingBox();
    expect(box?.height ?? 0).toBeLessThanOrEqual(34 * 16 + 1);
    expect(box?.y ?? 0).toBeGreaterThanOrEqual((bellBox?.y ?? 0) + (bellBox?.height ?? 0));
    await expectNoAxeViolationsWithOpenMenu(page);
    await page.keyboard.press("Escape");
    await expect(panel).toBeHidden();
    await expect(bell).toBeFocused();
  });
});

test.describe("focus", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  // Task: TASK-0305 AC-03
  test("is never hidden under the sticky header (WCAG 2.4.11)", async ({ page }) => {
    await page.goto("/account/security?mock=servers");
    await expect(page.locator("[data-account-columns]")).toBeVisible();
    const limit = await headerBottom(page);
    for (let step = 0; step < 40; step += 1) {
      await page.keyboard.press("Tab");
      // The header's own controls and the skip link are never under the
      // header; the page body is no stop. The sidebar stands beside the
      // header, so there the focused element itself must be on top.
      const box = await page.evaluate(() => {
        const element = document.activeElement;
        if (element === null || element === document.body) return null;
        if (element.closest("aside") !== null) {
          const { left, right, top, bottom } = element.getBoundingClientRect();
          const x = (Math.max(left, 0) + Math.min(right, innerWidth)) / 2;
          const y = (Math.max(top, 0) + Math.min(bottom, innerHeight)) / 2;
          return { onTop: element.contains(document.elementFromPoint(x, y)) };
        }
        if (element.closest("header, nav[aria-label]") !== null) return null;
        if (getComputedStyle(element).position === "fixed") return null;
        const rect = element.getBoundingClientRect();
        return { y: rect.y, height: rect.height };
      });
      if (box === null) continue;
      if ("onTop" in box) {
        expect(box.onTop, `step ${step}`).toBe(true);
        continue;
      }
      // Entirely behind the header would fail 2.4.11; partly is allowed, so
      // the bottom edge must be below it.
      expect(box.y + box.height, `step ${step}`).toBeGreaterThan(limit);
    }
  });

  // Task: TASK-0305 AC-03
  test("returns to the trigger when the sudo dialog closes", async ({ page }, testInfo) => {
    const text = uiText(testInfo);
    await page.goto("/account/security?mock=servers");
    const trigger = page.getByRole("button", { name: text("Create new codes") });
    await trigger.click();
    const dialog = page.getByRole("dialog");
    await expect(dialog).toBeVisible();
    await expectNoAxeViolations(page);
    // Six methods in two columns keep the dialog short (rule 7).
    const box = await dialog.boundingBox();
    expect(box?.height ?? 0).toBeLessThanOrEqual(800 * 0.85);
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(trigger).toBeFocused();
  });
});

const PAGES = [
  "/admin?mock=servers",
  "/admin?mock=empty",
  "/account?mock=servers",
  "/account/security?mock=servers",
  "/account/preferences?mock=servers",
  "/admin/settings?mock=servers",
  "/admin/settings?mock=servers#appearance",
  "/admin/settings?mock=servers#sign-in",
  "/admin/settings?mock=servers#network",
  "/admin/settings?mock=servers#data",
  "/admin/settings/mail?mock=servers",
  "/setup?mock=setup",
];

test.describe("reflow at 320 CSS px with German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });
  // Task: TASK-0305 AC-03
  for (const path of PAGES) {
    test(`no horizontal scroll on ${path}`, async ({ page }) => {
      await page.goto(path);
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await expectNoHorizontalScroll(page);
    });
  }
});

test.describe("zoom 200 % (640 CSS px of a 1280 px window)", () => {
  test.use({ viewport: { width: 640, height: 400 }, deviceScaleFactor: 2 });
  // Task: TASK-0305 AC-03
  for (const path of PAGES) {
    test(`no horizontal scroll and no clipped text on ${path}`, async ({ page }) => {
      await page.goto(path);
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await expectNoHorizontalScroll(page);
      await expectNoTruncation(page);
    });
  }
});

test.describe("long text", () => {
  // Task: TASK-0305 AC-02
  for (const path of PAGES) {
    test(`no clipped text on ${path}`, async ({ page }) => {
      await page.goto(path);
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await expectNoTruncation(page);
    });
  }
});

test.describe("reduced motion", () => {
  test.use({ reducedMotion: "reduce" });
  // Task: TASK-0305 AC-03
  test("the disclosure chevrons do not animate", async ({ page }) => {
    await page.goto("/admin?mock=servers");
    const chevron = page.locator("[data-widget=nodes] button svg");
    await expect(chevron).toBeVisible();
    // The app's reduced-motion rule leaves 0.01 ms, the conventional "off".
    const duration = await chevron.evaluate(
      (element) => Number.parseFloat(getComputedStyle(element).transitionDuration) * 1000,
    );
    expect(duration).toBeLessThan(1);
  });
});

for (const colorScheme of ["light", "dark"] as const) {
  test.describe(`axe (${colorScheme})`, () => {
    test.use({ colorScheme });
    // Task: TASK-0305 AC-03
    for (const path of PAGES) {
      test(`no violations on ${path}`, async ({ page }) => {
        await page.goto(path);
        await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
        await expectNoAxeViolations(page);
      });
    }
  });
}
