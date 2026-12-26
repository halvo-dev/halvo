// TASK-0180 (SPEC-0009 D25; P-AUTH-09): the saved display preferences take
// effect in the mock build. The navigation layout `top` shows the sidebar's
// entries in a bar with a keyboard-operable "More" menu, switches without a
// reload, reflows at 320 CSS px and passes axe in light and dark. The console
// uses the saved bundled font and size; the font files come only from this
// origin and only once a console is open.
import { expect, type Locator, type Page, test } from "@playwright/test";
import {
  expectNoAxeViolations,
  expectNoAxeViolationsWithOpenMenu,
  expectNoHorizontalScroll,
} from "./axe";
import { openAllNavGroups, recordCspViolations, unexpectedCspViolations } from "./helpers";

const PREFERENCES = "/account/preferences?mock=servers";
/** Without ?mock=, so the mock panel keeps the saved preferences. */
const CONSOLE = "/servers/srv_01jd0000000000000000000001";

async function saveDisplay(page: Page, change: (display: Locator) => Promise<void>) {
  // TASK-0288: display and console settings are sections of one form.
  const display = page.locator("main");
  await change(display);
  // TASK-0288: one save bar for the page, shown while there are changes.
  const save = page
    .getByRole("region", { name: "Unsaved changes" })
    .getByRole("button", { name: "Save" });
  await save.focus();
  await page.keyboard.press("Enter");
  await expect(
    page.getByRole("status").filter({ hasText: "Your preferences were saved." }),
  ).toBeVisible();
}

/** Chooses "Bar at the top" with the arrow keys and saves it. */
async function chooseTopBar(page: Page) {
  await saveDisplay(page, async (display) => {
    const sidebar = display.getByRole("radio", { name: "Sidebar on the left" });
    await expect(sidebar).toBeChecked();
    await sidebar.focus();
    await page.keyboard.press("ArrowRight");
    await expect(display.getByRole("radio", { name: "Bar at the top" })).toBeChecked();
  });
}

function mainNavigation(page: Page): Locator {
  return page.getByRole("navigation", { name: "Main" });
}

async function visibleLinkNames(nav: Locator): Promise<string[]> {
  await expect(nav.getByRole("link", { name: "Servers", exact: true })).toBeVisible();
  // TASK-0253: the sidebar's groups start closed; the bar has none.
  await openAllNavGroups(nav);
  // The mock root admin has one failed health check. Its badge arrives with
  // the health report after the entries; wait for it so every read sees the
  // same names (on Health or on "More").
  await expect(
    nav.locator('[data-badge="health"]').filter({ visible: true }).first(),
  ).toBeVisible();
  // The failed-checks shortcut under a list that scrolls is no entry of its own.
  const links = nav.locator("a:not([data-nav-failed-checks])").filter({ visible: true });
  return (await links.allInnerTexts()).map((name) => name.trim());
}

test("the top bar shows the sidebar's entries, switches without a reload and works by keyboard", async ({
  page,
}) => {
  // Wide enough for the sidebar (from 1081 px), too narrow for every entry in one bar.
  await page.setViewportSize({ width: 1200, height: 800 });
  await page.goto(PREFERENCES);
  const shell = page.locator("[data-navigation]");
  await expect(shell).toHaveAttribute("data-navigation", "sidebar");
  const sidebarNames = await visibleLinkNames(mainNavigation(page));
  expect(sidebarNames.length).toBeGreaterThan(10);
  await page.evaluate(() => {
    (window as unknown as { __sameDocument: boolean }).__sameDocument = true;
  });

  await chooseTopBar(page);
  await expect(shell).toHaveAttribute("data-navigation", "top");
  // Applied in the same document: no reload.
  expect(
    await page.evaluate(() => (window as unknown as { __sameDocument?: boolean }).__sameDocument),
  ).toBe(true);

  const nav = mainNavigation(page);
  const more = nav.getByRole("button", { name: "More" });
  await expect(more).toBeVisible();
  const barNames = await visibleLinkNames(nav);
  expect(barNames.length).toBeGreaterThan(0);
  // The bar keeps to one row.
  const heights = await nav
    .getByRole("link")
    .evaluateAll((links) => [...new Set(links.map((link) => link.getBoundingClientRect().top))]);
  expect(heights).toHaveLength(1);

  // Keyboard: open "More", walk the entries, close with Esc (focus returns).
  await more.focus();
  await page.keyboard.press("Enter");
  const menu = page.getByRole("menu");
  await expect(menu).toBeVisible();
  const menuNames = (await menu.getByRole("menuitem").allInnerTexts()).map((name) => name.trim());
  // Together the bar and the menu are exactly the sidebar's entries, in order.
  expect([...barNames, ...menuNames]).toEqual(sidebarNames);
  await page.keyboard.press("End");
  await expect(menu.getByRole("menuitem").last()).toBeFocused();
  await page.keyboard.press("Home");
  await expect(menu.getByRole("menuitem").first()).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(menu).toBeHidden();
  await expect(more).toBeFocused();

  // Opening it again and choosing the last entry navigates there.
  await page.keyboard.press("ArrowDown");
  await expect(menu.getByRole("menuitem").first()).toBeFocused();
  await page.keyboard.press("End");
  const last = menu.getByRole("menuitem").last();
  await expect(last).toBeFocused();
  const target = await last.getAttribute("href");
  expect(target).toMatch(/^\/admin\//);
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(new RegExp(`${target}$`));
  await expect(menu).toBeHidden();
  // The active entry sits in the menu, so "More" is marked active.
  await expect(more).toHaveAttribute("data-status", "active");
  await expect(shell).toHaveAttribute("data-navigation", "top");
});

test("a failed-check badge of an entry inside More stays visible on the trigger", async ({
  page,
}) => {
  await page.goto(PREFERENCES);
  await chooseTopBar(page);
  for (const width of [768, 1024, 1280, 1440]) {
    await page.setViewportSize({ width, height: 800 });
    const nav = mainNavigation(page);
    const more = nav.getByRole("button", { name: /^More/ });
    await expect(more).toBeVisible();
    // The mock root admin has one failed health check; Health is behind More at these widths.
    await expect(nav.getByRole("link", { name: /^Health/ })).toBeHidden();
    await expect(more.locator('[data-badge="health"]')).toBeVisible();
    await expect(more).toHaveAccessibleName(/^More \(1 check failed\)$/);
    // The badge fits: the bar still keeps to one row without page scroll.
    await expectNoHorizontalScroll(page);
  }
  const more = mainNavigation(page).getByRole("button", { name: /^More/ });
  await more.focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("menuitem", { name: /^Health/ })).toContainText("1 check failed");
});

test("a full load of a top-bar user never shows the sidebar first (CLS < 0.1 on /admin)", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto(PREFERENCES);
  await chooseTopBar(page);
  // Forget the per-browser hint, so the first render must come from the account itself.
  await page.evaluate(() => {
    for (const key of Object.keys(window.localStorage)) {
      if (key.startsWith("halvo.navigation.")) window.localStorage.removeItem(key);
    }
  });
  await page.addInitScript(() => {
    const record = { shift: 0, layouts: [] as (string | null)[] };
    Object.defineProperty(window, "__layoutRecord", { value: record });
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries() as (PerformanceEntry & {
        value: number;
        hadRecentInput: boolean;
      })[]) {
        if (!entry.hadRecentInput) record.shift += entry.value;
      }
    }).observe({ type: "layout-shift", buffered: true });
    new MutationObserver(() => {
      const value = document.querySelector("[data-navigation]")?.getAttribute("data-navigation");
      if (value !== undefined && value !== record.layouts.at(-1)) record.layouts.push(value);
    }).observe(document, {
      subtree: true,
      childList: true,
      attributes: true,
      attributeFilter: ["data-navigation"],
    });
  });

  await page.goto("/admin");
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  await page.waitForLoadState("networkidle");
  const record = await page.evaluate(
    () =>
      (window as unknown as { __layoutRecord: { shift: number; layouts: string[] } })
        .__layoutRecord,
  );
  expect(record.layouts).toEqual(["top"]);
  // The sum of all shifts bounds the CLS (largest session window) from above.
  expect(record.shift).toBeLessThan(0.1);
  // The layout is remembered for this user as a per-browser hint.
  expect(
    await page.evaluate(() =>
      Object.entries(window.localStorage).filter(([key]) => key.startsWith("halvo.navigation.")),
    ),
  ).toEqual([[expect.stringMatching(/^halvo\.navigation\.usr_/), "top"]]);
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`the top bar and its menu pass axe in ${colorScheme}`, async ({ page }) => {
    await page.emulateMedia({ colorScheme });
    await page.setViewportSize({ width: 1024, height: 800 });
    await page.goto(PREFERENCES);
    await chooseTopBar(page);
    await page.goto("/servers");
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
    await expect(page.locator("[data-navigation]")).toHaveAttribute("data-navigation", "top");
    await expectNoAxeViolations(page);

    const more = mainNavigation(page).getByRole("button", { name: "More" });
    await more.focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("menu")).toBeVisible();
    await expectNoAxeViolationsWithOpenMenu(page);
  });
}

test("the top layout hands over to the navigation drawer at 320 CSS px", async ({ page }) => {
  await page.goto(PREFERENCES);
  const sidebarNames = await visibleLinkNames(mainNavigation(page));
  await chooseTopBar(page);
  await page.setViewportSize({ width: 320, height: 800 });
  await page.goto("/servers");
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  await expect(page.locator("[data-navigation]")).toHaveAttribute("data-navigation", "top");

  // TASK-0253: no bar on a phone; the header's menu button opens every entry in a drawer.
  await expect(mainNavigation(page)).toBeHidden();
  await expectNoHorizontalScroll(page);
  await expectNoAxeViolations(page);
  const open = page.getByRole("button", { name: "Open navigation" });
  await open.focus();
  await page.keyboard.press("Enter");
  const drawer = page.getByRole("dialog", { name: "Navigation" });
  await expect(drawer).toBeVisible();
  expect(await visibleLinkNames(drawer.getByRole("navigation", { name: "Main" }))).toEqual(
    sidebarNames,
  );
  await expect(drawer.getByRole("button", { name: "More" })).toHaveCount(0);
});

test("the console uses the saved bundled font and size, loaded only there and only from this origin", async ({
  page,
  baseURL,
}) => {
  const violations = await recordCspViolations(page);
  const requests: string[] = [];
  page.on("request", (request) => requests.push(request.url()));
  // The UI faces of the shell (Inter, Overpass Mono) load on every
  // page; the console fonts are the ones that must stay console-only.
  const uiFace =
    /\/(assets\/(inter|overpass-mono)-latin(-ext)?-[\w-]+|fonts\/overpass-mono-symbols)\.woff2$/;
  const fontRequests = () =>
    requests.filter((url) => /\.(woff2?|ttf|otf)(\?|$)/.test(url) && !uiFace.test(url));

  await page.goto(PREFERENCES);
  await saveDisplay(page, async (display) => {
    await display.getByLabel("Font", { exact: true }).selectOption({ label: "JetBrains Mono" });
    await display.getByLabel("Font size in pixels").fill("18");
  });
  // The preferences page and the shell load no console font file and no font module.
  expect(fontRequests()).toEqual([]);
  expect(requests.filter((url) => /jetbrains-mono/.test(url))).toEqual([]);

  await page.goto(CONSOLE);
  const output = page.getByRole("region", { name: "Console output" });
  await expect(output).toContainText("Halvo test server ready");
  await expect(output).toHaveAttribute("data-console-font", "jetbrains_mono");
  const row = page.locator(".halvo-terminal .xterm-rows");
  await expect(row).toHaveCSS("font-size", "18px");
  await expect(row).toHaveCSS("font-family", /^"JetBrains Mono", ui-monospace/);
  expect(await page.evaluate(() => document.fonts.check('18px "JetBrains Mono"'))).toBe(true);

  // Only the latin faces of the chosen family, from this origin.
  const fonts = fontRequests();
  expect(fonts.length).toBeGreaterThan(0);
  for (const url of fonts) {
    expect(new URL(url).origin).toBe(new URL(baseURL ?? "").origin);
    expect(url).toMatch(/\/assets\/jetbrains-mono-latin-(400|700)-normal-[\w-]+\.woff2$/);
  }
  // No request of the whole visit left this origin (no font CDN).
  for (const url of requests) {
    expect(new URL(url).origin).toBe(new URL(baseURL ?? "").origin);
  }
  expect(unexpectedCspViolations(await violations())).toEqual([]);
  await expectNoAxeViolations(page);
});
