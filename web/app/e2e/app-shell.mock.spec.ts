// TASK-0253: the app shell keeps the header (and the sidebar) in place while
// the page scrolls, the sidebar scrolls on its own without moving the page,
// the admin pages sit in collapsible groups that remember their state, and
// below `md` the navigation is a drawer that works by keyboard alone.
import { expect, type Locator, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { openAllNavGroups } from "./helpers";
import { expectNoTruncation } from "./layout";

/** A page that is longer than the short viewports below. */
const LONG_PAGE = "/admin/nodes?mock=servers";

async function box(locator: Locator) {
  const rect = await locator.boundingBox();
  expect(rect).not.toBeNull();
  return rect;
}

/** Waits two frames, so a scroll has been painted and boxes are current. */
async function settle(page: Page) {
  await page.evaluate(
    () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))),
  );
}

test.describe("desktop: sticky header and independent sidebar", () => {
  test.use({ viewport: { width: 1024, height: 480 } });

  test("only the page content moves when the page scrolls", async ({ page }) => {
    await page.goto(LONG_PAGE);
    await expect(page.getByRole("heading", { level: 1, name: "Nodes" })).toBeVisible();
    const header = page.getByRole("banner");
    const sidebar = page.getByRole("navigation", { name: "Main" });
    const main = page.getByRole("main");
    const headerBefore = await box(header);
    const sidebarBefore = await box(sidebar);
    const mainBefore = await box(main);

    await main.hover();
    await page.mouse.wheel(0, 300);
    await expect.poll(() => page.evaluate(() => window.scrollY)).toBeGreaterThan(100);
    await settle(page);
    expect(await box(header)).toEqual(headerBefore);
    expect(await box(sidebar)).toEqual(sidebarBefore);
    expect((await box(main))?.y).toBeLessThan(mainBefore?.y ?? 0);
    // The sidebar fills the height below the header, with its own scroll box.
    expect(sidebarBefore?.y).toBe(headerBefore?.height);
    expect((sidebarBefore?.y ?? 0) + (sidebarBefore?.height ?? 0)).toBe(480);
    await expect(sidebar).toHaveCSS("overflow-y", "auto");
    await expect(sidebar).toHaveCSS("overscroll-behavior-y", "contain");
    await expect(sidebar).toHaveCSS("scrollbar-gutter", "stable");
  });

  test("scrolling the sidebar does not move the page, not even at its end", async ({ page }) => {
    await page.goto(LONG_PAGE);
    await expect(page.getByRole("heading", { level: 1, name: "Nodes" })).toBeVisible();
    const sidebar = page.getByRole("navigation", { name: "Main" });
    const main = page.getByRole("main");
    // With every group open the list is longer than this short window.
    await openAllNavGroups(sidebar);
    // The groups grow with a 200 ms height transition: scrolling before it ends
    // stops short of an end that is still moving away (TASK-0300, Linux CI).
    // Wait until nothing animates any more instead of awaiting `finished`: the
    // headings' hover colours are transitions too, and one that is interrupted
    // (the pointer leaves, the heading moves) is cancelled, which rejects its
    // `finished` with an AbortError (release:check on 8f1361c). A panel that is
    // about to grow still carries data-starting-style.
    await expect
      .poll(() =>
        sidebar.evaluate(
          (element) =>
            // Endless animations (a pulsing badge) never settle; only finite ones gate.
            element
              .getAnimations({ subtree: true })
              .filter((animation) => animation.effect?.getTiming().iterations !== Infinity).length +
            element.querySelectorAll("[data-starting-style], [data-ending-style]").length,
        ),
      )
      .toBe(0);
    // Clicking the headings may have scrolled them into view; start from the top.
    await page.evaluate(() => window.scrollTo({ top: 0, behavior: "instant" }));
    await sidebar.evaluate((element) => element.scrollTo({ top: 0, behavior: "instant" }));
    await settle(page);
    const mainBefore = await box(main);
    expect(await sidebar.evaluate((element) => element.scrollHeight > element.clientHeight)).toBe(
      true,
    );

    await sidebar.hover();
    // Far more than the sidebar can scroll: the rest must not chain into the page.
    await page.mouse.wheel(0, 2000);
    await expect
      .poll(() =>
        sidebar.evaluate(
          (element) => element.scrollTop >= element.scrollHeight - element.clientHeight - 1,
        ),
      )
      .toBe(true);
    await page.mouse.wheel(0, 500);
    await settle(page);
    expect(await page.evaluate(() => window.scrollY)).toBe(0);
    expect(await box(main)).toEqual(mainBefore);
    // The last entry is reachable.
    await expect(sidebar.getByRole("link", { name: "Settings" })).toBeInViewport();
  });

  test("groups start closed, open by keyboard, remember the choice and open for their page", async ({
    page,
  }) => {
    await page.goto("/servers?mock=servers");
    const sidebar = page.getByRole("navigation", { name: "Main" });
    await expect(sidebar.getByRole("link", { name: "Servers", exact: true })).toBeVisible();
    // A calm first view: two entries and four closed headings.
    await expect(sidebar.getByRole("button", { expanded: true })).toHaveCount(0);
    await expect(sidebar.getByRole("button", { expanded: false })).toHaveCount(4);
    expect(await sidebar.getByRole("link").count()).toBe(2);

    const access = sidebar.getByRole("button", { name: "Access" });
    await access.focus();
    await page.keyboard.press("Enter");
    await expect(access).toHaveAttribute("aria-expanded", "true");
    await expect(sidebar.getByRole("link", { name: "Roles" })).toBeVisible();
    await page.reload();
    await expect(access).toHaveAttribute("aria-expanded", "true");

    await access.focus();
    await page.keyboard.press("Enter");
    await expect(access).toHaveAttribute("aria-expanded", "false");
    await expect(sidebar.getByRole("link", { name: "Roles" })).toHaveCount(0);
    await page.reload();
    await expect(access).toHaveAttribute("aria-expanded", "false");

    // Opening a page of the closed group (here by URL) opens it; the rest stay closed.
    await page.goto("/admin/roles?mock=servers");
    await expect(access).toHaveAttribute("aria-expanded", "true");
    await expect(sidebar.getByRole("link", { name: "Roles" })).toHaveAttribute(
      "aria-current",
      "page",
    );
    await expect(sidebar.getByRole("button", { expanded: true })).toHaveCount(1);
  });

  test("the top-bar layout keeps its header and bar in place", async ({ page }) => {
    await page.goto("/account/preferences?mock=servers");
    const display = page.getByRole("region", { name: "Display" });
    await display.getByRole("radio", { name: "Bar at the top" }).check();
    await page
      .getByRole("region", { name: "Unsaved changes" })
      .getByRole("button", { name: "Save" })
      .click();
    await expect(
      page.getByRole("status").filter({ hasText: "Your preferences were saved." }),
    ).toBeVisible();
    // Without ?mock=, so the mock panel keeps the saved preference.
    await page.goto("/admin/nodes");
    await expect(page.locator("[data-navigation]")).toHaveAttribute("data-navigation", "top");
    const top = page.locator("[data-shell=top]");
    const before = await box(top);
    await page.mouse.wheel(0, 300);
    await expect.poll(() => page.evaluate(() => window.scrollY)).toBeGreaterThan(100);
    await settle(page);
    expect(await box(top)).toEqual(before);
    // Focused content scrolled into view stays clear of the taller sticky block.
    expect(
      await page.evaluate(() => getComputedStyle(document.documentElement).scrollPaddingTop),
    ).toBe(`${Math.ceil(before?.height ?? 0)}px`);
  });

  for (const colorScheme of ["light", "dark"] as const) {
    test(`axe: grouped sidebar, closed and open groups (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await page.goto("/servers?mock=servers");
      const sidebar = page.getByRole("navigation", { name: "Main" });
      await expect(sidebar.getByRole("button", { name: /^System/ })).toBeVisible();
      await expectNoAxeViolations(page);
      await sidebar.getByRole("button", { name: "Infrastructure" }).click();
      await expect(sidebar.getByRole("link", { name: "Nodes" })).toBeVisible();
      await expectNoAxeViolations(page);
    });
  }
});

// TASK-0262: the counts of the closed groups sit in one right-aligned column,
// whether or not a group carries a badge (a failed health check on "System").
test.describe("closed group counts line up", () => {
  test.use({ viewport: { width: 1280, height: 900 } });

  for (const [scenario, withBadge] of [
    ["servers", true],
    ["empty", false],
  ] as const) {
    test(`right edges are equal (${withBadge ? "with" : "without"} a health badge)`, async ({
      page,
    }) => {
      await page.goto(`/servers?mock=${scenario}`);
      const sidebar = page.getByRole("navigation", { name: "Main" });
      await expect(sidebar.getByRole("link", { name: "Servers", exact: true })).toBeVisible();
      const counts = sidebar.locator("[data-nav-group-count]");
      await expect(counts).toHaveCount(4);
      await expect(sidebar.locator('[data-badge="health"]')).toHaveCount(withBadge ? 1 : 0);
      const rights = await counts.evaluateAll((spans) =>
        spans.map((span) => span.getBoundingClientRect().right),
      );
      for (const right of rights) expect(right).toBeCloseTo(rights[0] ?? 0, 1);
      if (withBadge) {
        // The badge sits to the left of the count, never between it and the edge.
        const badge = await box(sidebar.locator('[data-badge="health"]'));
        expect((badge?.x ?? 0) + (badge?.width ?? 0)).toBeLessThanOrEqual(Math.min(...rights) - 1);
      }
    });
  }
});

test.describe("long German labels in the sidebar (240 px from md, 256 px from lg)", () => {
  test.use({ viewport: { width: 1280, height: 900 }, locale: "de-DE" });

  test("every entry and heading fits without clipping", async ({ page }) => {
    await page.goto("/servers?mock=servers");
    const sidebar = page.getByRole("navigation", { name: "Hauptnavigation" });
    await expect(sidebar.getByRole("link", { name: "Server", exact: true })).toBeVisible();
    await openAllNavGroups(sidebar);
    await expect(sidebar.getByRole("link", { name: "Anwendungs-API-Schlüssel" })).toBeVisible();
    await expect(sidebar.getByRole("button", { name: "Server & Spiele" })).toBeVisible();
    expect(Math.round((await box(sidebar))?.width ?? 0)).toBe(256);
    await expectNoTruncation(page);
    // Each entry stays on one line at this width.
    const heights = await sidebar
      .getByRole("link")
      .evaluateAll((links) => links.map((link) => link.getBoundingClientRect().height));
    for (const height of heights) expect(height).toBeLessThanOrEqual(36);

    // At 240 px (md to lg) the longest label wraps onto a second line instead of clipping.
    await page.setViewportSize({ width: 1000, height: 900 });
    await expect.poll(async () => Math.round((await box(sidebar))?.width ?? 0)).toBe(240);
    await expectNoTruncation(page);
    await expectNoHorizontalScroll(page);
  });
});

test.describe("phone: navigation drawer", () => {
  test.use({ viewport: { width: 390, height: 700 } });

  test("opens, traps focus, closes with Esc and returns focus, all by keyboard", async ({
    page,
  }) => {
    await page.goto(LONG_PAGE);
    await expect(page.getByRole("heading", { level: 1, name: "Nodes" })).toBeVisible();
    // No sidebar on a phone; the header stays in place while the page scrolls.
    await expect(page.getByRole("navigation", { name: "Main" })).toBeHidden();
    const header = page.getByRole("banner");
    const headerBefore = await box(header);
    await page.mouse.wheel(0, 400);
    await expect.poll(() => page.evaluate(() => window.scrollY)).toBeGreaterThan(100);
    await settle(page);
    expect(await box(header)).toEqual(headerBefore);

    const open = page.getByRole("button", { name: "Open navigation" });
    await open.focus();
    await page.keyboard.press("Enter");
    const drawer = page.getByRole("dialog", { name: "Navigation" });
    await expect(drawer).toBeVisible();
    // The modal drawer hides the rest of the page from the accessibility tree.
    await expect(page.locator('button[aria-label="Open navigation"]')).toHaveAttribute(
      "aria-expanded",
      "true",
    );
    // Focus moved inside, and Tab/Shift+Tab never leave the drawer.
    await expect
      .poll(() => drawer.evaluate((element) => element.contains(document.activeElement)))
      .toBe(true);
    // Base UI's focus guards hand focus back into the drawer after the wrap,
    // so each step is read once focus has settled.
    const focusInside = () =>
      drawer.evaluate((element) => element.contains(document.activeElement));
    for (let step = 0; step < 30; step += 1) {
      await page.keyboard.press("Tab");
      await expect.poll(focusInside).toBe(true);
    }
    for (let step = 0; step < 3; step += 1) {
      await page.keyboard.press("Shift+Tab");
      await expect.poll(focusInside).toBe(true);
    }

    await page.keyboard.press("Escape");
    await expect(drawer).toBeHidden();
    await expect(open).toBeFocused();
    await expect(open).toHaveAttribute("aria-expanded", "false");
  });

  test("following a link navigates and closes the drawer", async ({ page }) => {
    await page.goto("/servers?mock=servers");
    const open = page.getByRole("button", { name: "Open navigation" });
    await open.focus();
    await page.keyboard.press("Enter");
    const drawer = page.getByRole("dialog", { name: "Navigation" });
    const access = drawer.getByRole("button", { name: "Access" });
    await access.focus();
    await page.keyboard.press("Enter");
    await drawer.getByRole("link", { name: "Webhooks" }).focus();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/\/admin\/webhooks$/);
    await expect(drawer).toBeHidden();
    await expect(page.getByRole("heading", { level: 1, name: "Webhooks" })).toBeFocused();
  });

  test("the close button closes it and returns focus", async ({ page }) => {
    await page.goto("/servers?mock=servers");
    const open = page.getByRole("button", { name: "Open navigation" });
    await open.click();
    const drawer = page.getByRole("dialog", { name: "Navigation" });
    await drawer.getByRole("button", { name: "Close navigation" }).click();
    await expect(drawer).toBeHidden();
    await expect(open).toBeFocused();
  });

  for (const colorScheme of ["light", "dark"] as const) {
    test(`axe and reflow at 320 CSS px with the drawer open (${colorScheme})`, async ({ page }) => {
      await page.setViewportSize({ width: 320, height: 640 });
      await page.emulateMedia({ colorScheme });
      await page.goto("/servers?mock=servers");
      await expect(page.getByRole("heading", { level: 1, name: "Servers" })).toBeVisible();
      await expectNoHorizontalScroll(page);
      await expectNoAxeViolations(page);
      await page.getByRole("button", { name: "Open navigation" }).click();
      const drawer = page.getByRole("dialog", { name: "Navigation" });
      await expect(drawer).toBeVisible();
      await expectNoHorizontalScroll(page);
      await expectNoTruncation(page);
      await expectNoAxeViolations(page);
    });
  }
});
