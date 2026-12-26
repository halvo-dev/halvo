// TASK-0253, Alpenglow B2: the app shell keeps the header and the full-height
// sidebar in place while the page scrolls, the sidebar's list scrolls on its
// own without moving the page (its foot stays), the admin pages sit in
// collapsible groups that remember their state, the sidebar can be hidden, and
// up to 1080 px the navigation is a drawer that works by keyboard alone.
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

/** The desktop sidebar: brand, navigation, account block. */
function sidebarOf(page: Page) {
  return page.getByRole("complementary", { name: /^(Sidebar|Seitenleiste)$/ });
}

/** Waits two frames, so a scroll has been painted and boxes are current. */
async function settle(page: Page) {
  await page.evaluate(
    () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))),
  );
}

test.describe("desktop: sticky header and independent sidebar", () => {
  test.use({ viewport: { width: 1200, height: 480 } });

  test("only the page content moves when the page scrolls", async ({ page }) => {
    await page.goto(LONG_PAGE);
    await expect(page.getByRole("heading", { level: 1, name: "Nodes" })).toBeVisible();
    const header = page.getByRole("banner");
    const sidebar = sidebarOf(page);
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
    // The sidebar fills the window beside the header, its list has its own scroll box.
    expect(sidebarBefore?.y).toBe(0);
    expect(sidebarBefore?.height).toBe(480);
    expect(headerBefore?.x).toBe(sidebarBefore?.width);
    const list = sidebar.locator("[data-nav-scroll]");
    await expect(list).toHaveCSS("overflow-y", "auto");
    await expect(list).toHaveCSS("overscroll-behavior-y", "contain");
    await expect(list).toHaveCSS("scrollbar-gutter", "stable");
  });

  test("scrolling the sidebar does not move the page, not even at its end", async ({ page }) => {
    await page.goto(LONG_PAGE);
    await expect(page.getByRole("heading", { level: 1, name: "Nodes" })).toBeVisible();
    const nav = page.getByRole("navigation", { name: "Main" });
    const sidebar = nav.locator("[data-nav-scroll]");
    const main = page.getByRole("main");
    // The foot never scrolls away.
    const settings = nav.getByRole("link", { name: "Settings" });
    await expect(settings).toBeInViewport({ ratio: 1 });
    // With every group open the list is longer than this short window.
    await openAllNavGroups(nav);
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
    await expect(sidebar.getByRole("link", { name: "Updates" })).toBeInViewport({ ratio: 1 });
    await expect(settings).toBeInViewport({ ratio: 1 });
  });

  test("Access and System start folded, open by keyboard, remember the choice and open for their page", async ({
    page,
  }) => {
    await page.goto("/servers?mock=servers");
    const sidebar = page.getByRole("navigation", { name: "Main" });
    await expect(sidebar.getByRole("link", { name: "Servers", exact: true })).toBeVisible();
    // The first view: four top entries, two open groups, two folded ones and Settings.
    await expect(sidebar.getByRole("button", { expanded: true })).toHaveText([
      "Infrastructure",
      "Management",
    ]);
    await expect(sidebar.getByRole("button", { expanded: false })).toHaveCount(2);
    // The failed-checks shortcut at the foot is no entry: it stands there only while the list scrolls.
    expect(await sidebar.locator("a:not([data-nav-failed-checks])").count()).toBe(13);

    const access = sidebar.getByRole("button", { name: "Access" });
    await access.focus();
    await page.keyboard.press("Enter");
    await expect(access).toHaveAttribute("aria-expanded", "true");
    await expect(sidebar.getByRole("link", { name: "Webhooks" })).toBeVisible();
    await page.reload();
    await expect(access).toHaveAttribute("aria-expanded", "true");

    await access.focus();
    await page.keyboard.press("Enter");
    await expect(access).toHaveAttribute("aria-expanded", "false");
    await expect(sidebar.getByRole("link", { name: "Webhooks" })).toHaveCount(0);
    await page.reload();
    await expect(access).toHaveAttribute("aria-expanded", "false");

    // Opening a page of the closed group (here by URL) opens it; the other stays folded.
    await page.goto("/admin/webhooks?mock=servers");
    await expect(access).toHaveAttribute("aria-expanded", "true");
    await expect(sidebar.getByRole("link", { name: "Webhooks" })).toHaveAttribute(
      "aria-current",
      "page",
    );
    await expect(sidebar.getByRole("button", { expanded: true })).toHaveCount(3);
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
      await sidebar.getByRole("button", { name: "Access" }).click();
      await expect(sidebar.getByRole("link", { name: "Webhooks" })).toBeVisible();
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
      await expect(counts).toHaveCount(2);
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

test.describe("long German labels in the sidebar (206, 234 and 258 px)", () => {
  test.use({ viewport: { width: 1650, height: 1000 }, locale: "de-DE" });

  test("every entry and heading fits without clipping", async ({ page }) => {
    await page.goto("/servers?mock=servers");
    const sidebar = page.getByRole("navigation", { name: "Hauptnavigation" });
    await expect(sidebar.getByRole("link", { name: "Server", exact: true })).toBeVisible();
    await openAllNavGroups(sidebar);
    await expect(sidebar.getByRole("link", { name: "Anwendungs-API-Schlüssel" })).toBeVisible();
    await expect(sidebar.getByRole("button", { name: "Verwaltung" })).toBeVisible();
    expect(Math.round((await box(sidebarOf(page)))?.width ?? 0)).toBe(258);
    await expectNoTruncation(page);
    // At this width every entry stays on one line.
    const heights = () =>
      sidebar
        .locator("a:not([data-nav-failed-checks])")
        .evaluateAll((links) => links.map((link) => link.getBoundingClientRect().height));
    for (const height of await heights()) expect(height).toBeLessThanOrEqual(40);

    // Narrower, the longest label wraps onto a second line instead of clipping.
    for (const [width, expected] of [
      [1440, 234],
      [1250, 206],
      [1081, 206],
    ] as const) {
      await page.setViewportSize({ width, height: 1000 });
      await expect
        .poll(async () => Math.round((await box(sidebarOf(page)))?.width ?? 0))
        .toBe(expected);
      await expectNoTruncation(page);
      await expectNoHorizontalScroll(page);
      expect((await heights()).filter((height) => height > 40)).toHaveLength(1);
    }
  });
});

test.describe("a low window (1280 × 640)", () => {
  test.use({ viewport: { width: 1280, height: 640 } });

  test("every entry, Settings and the account menu are reachable by keyboard", async ({ page }) => {
    await page.goto("/servers?mock=servers");
    const nav = page.getByRole("navigation", { name: "Main" });
    const links = nav.locator("a:not([data-nav-failed-checks])");
    await expect(links).toHaveCount(13);
    await openAllNavGroups(nav);
    await expect(links).toHaveCount(19);
    // With the failed-checks shortcut, which stands at the foot beside Settings.
    const total = await nav.getByRole("link").count();
    await links.first().focus();
    const list = await box(nav.locator("[data-nav-scroll]"));
    const bottom = (list?.y ?? 0) + (list?.height ?? 0);
    const reached = new Set<string>();
    // 20 links, 4 group headings and the account block.
    for (let step = 0; step < total + 4; step += 1) {
      const focused = nav.locator("a:focus");
      if ((await focused.count()) === 1) {
        await expect(focused).toBeInViewport({ ratio: 1 });
        const name = ((await focused.textContent()) ?? "").trim();
        reached.add(name);
        // Nothing hides behind the foot.
        const rect = await box(focused);
        if (name !== "Settings" && name !== "1 check failed") {
          expect((rect?.y ?? 0) + (rect?.height ?? 0), name).toBeLessThanOrEqual(bottom + 1);
        }
      }
      await page.keyboard.press("Tab");
    }
    expect(reached.size).toBe(total);
    const account = sidebarOf(page).getByRole("button", { name: "User menu" });
    await expect(account).toBeFocused();
    await expect(account).toBeInViewport({ ratio: 1 });
    await page.keyboard.press("Enter");
    const menu = page.getByRole("menu");
    await expect(menu.getByRole("menuitem", { name: "Sign out" })).toBeInViewport({ ratio: 1 });
    await page.keyboard.press("Escape");
    await expect(menu).toBeHidden();
    await expect(account).toBeFocused();
  });
});

test.describe("hiding the sidebar", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  test("works by keyboard, gives the page the room and is remembered", async ({ page }) => {
    await page.goto("/servers?mock=servers");
    const toggle = page.getByRole("button", { name: "Sidebar" });
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
    await expect(page.getByRole("button", { name: "Open navigation" })).toBeHidden();
    await toggle.focus();
    await page.keyboard.press("Enter");
    await expect(sidebarOf(page)).toHaveCount(0);
    await expect(toggle).toBeFocused();
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect((await box(page.getByRole("banner")))?.width).toBe(1280);
    await expectNoAxeViolations(page);
    await page.reload();
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await expect(sidebarOf(page)).toHaveCount(0);
    // In a small window the drawer still has everything.
    await page.setViewportSize({ width: 1080, height: 800 });
    await page.getByRole("button", { name: "Open navigation" }).click();
    await expect(
      page.getByRole("dialog", { name: "Navigation" }).getByRole("link", { name: "Settings" }),
    ).toBeVisible();
    // Growing the window closes the drawer; the choice still holds.
    await page.setViewportSize({ width: 1081, height: 800 });
    await expect(page.getByRole("dialog", { name: "Navigation" })).toBeHidden();
    await expect(sidebarOf(page)).toHaveCount(0);
    await toggle.click();
    await expect(sidebarOf(page)).toBeVisible();
  });

  test("takes the focus from an entry when pressed without focus", async ({ page }) => {
    await page.goto("/servers?mock=servers");
    const toggle = page.getByRole("button", { name: "Sidebar" });
    await sidebarOf(page).getByRole("link", { name: "Settings" }).focus();
    // Safari and screen readers press a button without moving the focus to it.
    await toggle.evaluate((element) => (element as HTMLElement).click());
    await expect(sidebarOf(page)).toHaveCount(0);
    await expect(toggle).toBeFocused();
  });
});

test.describe("crossing the drawer's width", () => {
  test.use({ viewport: { width: 1200, height: 800 } });

  for (const [control, find] of [
    ["the account button", (page: Page) => page.getByRole("button", { name: "User menu" })],
    ["an entry", (page: Page) => sidebarOf(page).getByRole("link", { name: "Settings" })],
    ["a group heading", (page: Page) => sidebarOf(page).getByRole("button", { name: "Access" })],
    ["the sidebar toggle", (page: Page) => page.getByRole("button", { name: "Sidebar" })],
  ] as const) {
    test(`hands the focus of ${control} to the drawer button`, async ({ page }) => {
      await page.goto("/servers?mock=servers");
      await find(page).focus();
      await page.setViewportSize({ width: 1000, height: 800 });
      await expect(page.getByRole("button", { name: "Open navigation" })).toBeFocused();
    });
  }

  test("closes an open account menu, so the page scrolls again", async ({ page }) => {
    await page.goto(LONG_PAGE);
    await page.getByRole("button", { name: "User menu" }).focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("menu")).toBeVisible();
    await page.setViewportSize({ width: 1000, height: 600 });
    await expect(page.getByRole("button", { name: "Open navigation" })).toBeFocused();
    await expect(page.locator('[role="menu"]')).toHaveCount(0);
    await page.mouse.move(500, 400);
    await page.mouse.wheel(0, 400);
    await expect.poll(() => page.evaluate(() => window.scrollY)).toBeGreaterThan(100);
  });

  test("leaves the focus of the page alone", async ({ page }) => {
    await page.goto("/servers?mock=servers");
    const search = page.getByRole("textbox", { name: "Search" }).or(page.getByRole("searchbox"));
    await search.first().focus();
    await page.setViewportSize({ width: 1000, height: 800 });
    await expect(page.getByRole("button", { name: "Open navigation" })).toBeVisible();
    await expect(search.first()).toBeFocused();
  });
});

/** Answers the account update with an error; the mock panel has no scenario for it. */
async function failLanguageSave(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const original = window.fetch;
    window.fetch = async (input, init) => {
      const request = new Request(input, init);
      if (request.method !== "PATCH" || !request.url.endsWith("/api/client/account")) {
        return original(request);
      }
      return new Response(JSON.stringify({ code: "internal", status: 500, title: "Internal" }), {
        status: 500,
        headers: { "content-type": "application/problem+json" },
      });
    };
    // Whether the notice was reachable for a screen reader when it appeared.
    const seen: boolean[] = [];
    Object.assign(window, { __noticeHidden: seen });
    new MutationObserver((records) => {
      for (const node of records.flatMap((record) => [...record.addedNodes])) {
        if (!(node instanceof Element)) continue;
        const notice = node.matches("[data-notice]") ? node : node.querySelector("[data-notice]");
        if (notice !== null) seen.push(notice.closest("[aria-hidden=true], [inert]") !== null);
      }
    }).observe(document, { subtree: true, childList: true });
  });
}

/** Whether the current entry is fully inside the scrolling list of its panel. */
async function expectCurrentEntryInList(panel: Locator, name: string) {
  const entry = panel.locator("[data-nav-scroll] a[aria-current=page]");
  await expect(entry).toHaveText(name);
  await expect
    .poll(async () => {
      const list = await box(panel.locator("[data-nav-scroll]"));
      const link = await box(entry);
      if (list === null || link === null) return false;
      return link.y >= list.y && link.y + link.height <= list.y + list.height;
    })
    .toBe(true);
}

test.describe("the current entry in the sidebar", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  const scrollOf = (list: Locator) => list.evaluate((element) => element.scrollTop);

  for (const reducedMotion of ["no-preference", "reduce"] as const) {
    test(`is fully visible when a page of a low group opens (motion: ${reducedMotion})`, async ({
      page,
    }) => {
      await page.emulateMedia({ reducedMotion });
      for (const [path, name] of [
        ["/admin/webhooks", "Webhooks"],
        ["/admin/logs", "Panel logs"],
        ["/admin/updates", "Updates"],
      ] as const) {
        await page.goto(`${path}?mock=servers`);
        await expectCurrentEntryInList(sidebarOf(page), name);
        expect(await page.evaluate(() => window.scrollY)).toBe(0);
        await expect(sidebarOf(page).locator(":focus")).toHaveCount(0);
      }
    });
  }

  test("follows a group that opens for a page reached from elsewhere", async ({ page }) => {
    await page.goto("/servers?mock=servers");
    const sidebar = sidebarOf(page);
    await expect(sidebar.getByRole("button", { name: /^System/ })).toHaveAttribute(
      "aria-expanded",
      "false",
    );
    await page.keyboard.press("ControlOrMeta+k");
    await page.getByRole("combobox").fill("Updates");
    await page
      .getByRole("option", { name: /^Updates/ })
      .first()
      .click();
    await expect(page).toHaveURL(/\/admin\/updates/);
    await expectCurrentEntryInList(sidebar, "Updates");
    expect(await page.evaluate(() => window.scrollY)).toBe(0);
  });

  test("shows again when the user opens its group by keyboard, which keeps the focus", async ({
    page,
  }) => {
    await page.goto("/admin/updates?mock=servers");
    const sidebar = sidebarOf(page);
    await expectCurrentEntryInList(sidebar, "Updates");
    const system = sidebar.getByRole("button", { name: /^System/ });
    await system.focus();
    await page.keyboard.press("Enter");
    await expect(system).toHaveAttribute("aria-expanded", "false");
    await expect(sidebar.getByRole("link", { name: "Updates" })).toHaveCount(0);
    await page.keyboard.press("Enter");
    await expect(system).toHaveAttribute("aria-expanded", "true");
    await expectCurrentEntryInList(sidebar, "Updates");
    await expect(system).toBeFocused();
  });

  test("leaves the list where the user scrolled it", async ({ page }) => {
    await page.goto("/admin/updates?mock=servers");
    const sidebar = sidebarOf(page);
    const list = sidebar.locator("[data-nav-scroll]");
    await expectCurrentEntryInList(sidebar, "Updates");
    await list.hover();
    await page.mouse.wheel(0, -2000);
    await expect.poll(() => scrollOf(list)).toBe(0);
    // Neither a smaller window nor another group brings the list back.
    await page.setViewportSize({ width: 1440, height: 800 });
    await settle(page);
    expect(await scrollOf(list)).toBe(0);
    const infrastructure = sidebar.getByRole("button", { name: /^Infrastructure/ });
    await infrastructure.click();
    await expect(sidebar.getByRole("link", { name: "Mounts" })).toHaveCount(0);
    await infrastructure.click();
    await expect(sidebar.getByRole("link", { name: "Mounts" })).toBeVisible();
    await settle(page);
    expect(await scrollOf(list)).toBe(0);
  });

  test("stays in view in a window so low that the whole panel scrolls", async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 360 });
    await page.goto("/admin/updates?mock=servers");
    await expect(
      sidebarOf(page).getByRole("link", { name: "Updates", exact: true }),
    ).toBeInViewport({ ratio: 1 });
    expect(await page.evaluate(() => window.scrollY)).toBe(0);
  });

  test("is fully visible in the drawer too", async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 700 });
    await page.goto("/admin/updates?mock=servers");
    await page.getByRole("button", { name: "Open navigation" }).click();
    const drawer = page.getByRole("dialog", { name: "Navigation" });
    await expectCurrentEntryInList(drawer, "Updates");
    expect(await page.evaluate(() => window.scrollY)).toBe(0);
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

  test("the account menu opens inside the drawer, and Escape closes one at a time", async ({
    page,
  }) => {
    await page.goto("/servers?mock=servers");
    const open = page.getByRole("button", { name: "Open navigation" });
    await open.focus();
    await page.keyboard.press("Enter");
    const drawer = page.getByRole("dialog", { name: "Navigation" });
    const account = drawer.getByRole("button", { name: "User menu" });
    await account.focus();
    await page.keyboard.press("Enter");
    const menu = page.getByRole("menu");
    await expect(menu.getByRole("menuitem", { name: "Sign out" })).toBeInViewport({ ratio: 1 });
    await page.keyboard.press("Escape");
    await expect(menu).toBeHidden();
    await expect(drawer).toBeVisible();
    await expect(account).toBeFocused();
    await page.keyboard.press("Enter");
    await menu.getByRole("menuitem", { name: "Security and sign-in" }).focus();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/\/account\/security$/);
    await expect(drawer).toBeHidden();
    await page.goBack();
    await expect(page).toHaveURL(/\/servers/);
    await open.click();
    await account.click();
    await menu.getByRole("menuitem", { name: "Sign out" }).click({ scroll: "none" });
    await expect(page).toHaveURL(/\/login/);
  });

  test("a language that cannot be saved is reported where the user is", async ({ page }) => {
    await failLanguageSave(page);
    await page.goto("/servers?mock=servers");
    const open = page.getByRole("button", { name: "Open navigation" });
    await open.focus();
    await page.keyboard.press("Enter");
    const drawer = page.getByRole("dialog", { name: "Navigation" });
    await drawer.getByRole("button", { name: "User menu" }).focus();
    await page.keyboard.press("Enter");
    await page.getByRole("menuitemradio", { name: "Deutsch" }).focus();
    await page.keyboard.press("Enter");
    const notice = page.getByRole("alert").filter({ hasText: "language could not be saved" });
    await expect(notice).toBeInViewport({ ratio: 1 });
    await expect(notice).toHaveCount(1);
    await expect(drawer).toBeHidden();
    await expect(open).toBeFocused();
    // It appeared once, and not behind a modal, where it would not be announced.
    expect(await page.evaluate(() => Reflect.get(window, "__noticeHidden"))).toEqual([false]);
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

for (const colorScheme of ["dark", "light"] as const) {
  test(`axe: the shell in forced colours (${colorScheme})`, async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.emulateMedia({ forcedColors: "active", colorScheme });
    await page.goto("/servers?mock=servers");
    await expect(page.locator("[data-server-row]").first()).toBeVisible();
    await expectNoAxeViolations(page);
  });
}

test("forced colours mark the current page and the current tab", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.emulateMedia({ forcedColors: "active" });
  await page.goto("/admin/backups?mock=servers");
  const background = (locator: Locator, pseudo?: string) =>
    locator.evaluate((element, part) => getComputedStyle(element, part).backgroundColor, pseudo);
  const entry = page.locator('nav a[data-status="active"]').first();
  const other = page.locator("nav a:not([data-status])").first();
  await expect(entry).toBeVisible();
  expect(await background(entry)).not.toBe(await background(other));
  const tab = page.locator("[data-section-tabs] [aria-current=page]");
  expect(await background(tab, "::after")).toBe(await background(entry));
});

test.describe("German on a narrow phone", () => {
  test.use({ locale: "de-DE", viewport: { width: 320, height: 800 } });

  test("the bar's title stays on one line and short words are not split", async ({ page }) => {
    await page.goto("/admin/transfers?mock=servers");
    const title = page.locator("[data-shell=context]");
    await expect(title).toHaveAttribute("title", "Übertragungen");
    const box = await title.evaluate((element) => ({
      height: element.getBoundingClientRect().height,
      line: Number.parseFloat(getComputedStyle(element).lineHeight),
    }));
    expect(box.height).toBeLessThan(box.line * 1.5);
    // The height of a word in a box too narrow for it: one line if it may not split.
    const lines = await page.evaluate(() =>
      ["Panel", "Serverliste", "Wiederherstellung"].map((word) => {
        const probe = document.createElement("p");
        probe.style.cssText = "width:3.6em;overflow-wrap:normal;line-height:20px";
        probe.textContent = word;
        document.querySelector("main")?.append(probe);
        const count = Math.round(probe.getBoundingClientRect().height / 20);
        probe.style.width = "2em";
        const narrow = Math.round(probe.getBoundingClientRect().height / 20);
        probe.remove();
        return [count, narrow];
      }),
    );
    expect(lines[0]).toEqual([1, 1]);
    expect(lines[2]?.[0]).toBeGreaterThan(1);
  });
});
