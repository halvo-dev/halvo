// TASK-0600 (F2-UI-03): the shell applies the account's navigation layout
// "Top bar and sidebar", content width and button style, and a sign-in without
// a target page can start in the admin area. In the mock build: phone, tablet
// and desktop, keyboard order, first paint without a jump, axe in both themes.
import { expect, type Locator, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { MOCK_PASSWORD, openAllNavGroups } from "./helpers";

const PREFERENCES = "/account/preferences?mock=servers";
const EVERYDAY = ["Dashboard", "Servers", "Backups", "Audit log"];

const shell = (page: Page) => page.locator("[data-navigation]");
const bar = (page: Page) => page.getByRole("navigation", { name: "Main", exact: true });
const side = (page: Page) => page.getByRole("navigation", { name: "Admin area" });
const label = (page: Page) => page.locator("[data-button-label]");

/** Saves `change` on the preferences page; pages opened without ?mock= keep it. */
async function choose(
  page: Page,
  change: (display: Locator) => Promise<void>,
  from: string = PREFERENCES,
) {
  await page.goto(from);
  await change(page.getByRole("region", { name: "Display" }));
  const unsaved = page.getByRole("region", { name: "Unsaved changes" });
  await unsaved.getByRole("button", { name: "Save" }).press("Enter");
  await expect(unsaved).toHaveCount(0);
}

const chooseMixed = (page: Page) =>
  choose(page, (display) => display.getByRole("radio", { name: "Top bar and sidebar" }).check());
const chooseIconOnly = (page: Page, from?: string) =>
  choose(
    page,
    async (display) => {
      await display.getByLabel("Button style").selectOption("icon_button");
    },
    from,
  );

async function names(nav: Locator): Promise<string[]> {
  const links = nav.locator("a:not([data-nav-failed-checks])").filter({ visible: true });
  return (await links.allInnerTexts()).map((name) => name.trim());
}

/** Tabs through the page and returns the boxes of the controls outside `main`, in focus order. */
async function shellStops(page: Page) {
  const stops: { x: number; y: number; area: string }[] = [];
  await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
  for (let step = 0; step < 80; step += 1) {
    await page.keyboard.press("Tab");
    const stop = await page.evaluate(() => {
      const element = document.activeElement;
      if (element === null || element === document.body) return undefined;
      if (element.closest("main") !== null) return undefined;
      const { x, y } = element.getBoundingClientRect();
      const area = element.closest("aside")
        ? "sidebar"
        : element.closest("header")
          ? "header"
          : element.closest("nav")
            ? "bar"
            : "skip";
      return { x, y, area };
    });
    if (stop === undefined) break;
    stops.push(stop);
  }
  return stops;
}

// Task: TASK-0600 AC-01
test.describe("top bar and sidebar", () => {
  test("desktop: every entry has one place and the focus follows the eye", async ({ page }) => {
    // High enough that the open groups do not scroll: positions stay comparable.
    await page.setViewportSize({ width: 1440, height: 1400 });
    await chooseMixed(page);
    await expect(shell(page)).toHaveAttribute("data-navigation", "mixed");
    await page.goto("/servers");
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
    expect(await names(bar(page))).toEqual(EVERYDAY);
    await openAllNavGroups(side(page));
    const inSidebar = await names(side(page));
    expect(inSidebar.length).toBeGreaterThan(8);
    expect(inSidebar.filter((name) => EVERYDAY.includes(name))).toEqual([]);

    // A fresh page: opening the groups left the starting point of Tab there.
    await page.reload();
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
    const stops = await shellStops(page);
    const areas = stops.map((stop) => stop.area).filter((area, i, all) => area !== all[i - 1]);
    expect(areas).toEqual(["skip", "sidebar", "header", "bar"]);
    // Down the sidebar; along the header and along the bar.
    const along = (area: string, axis: "x" | "y") =>
      stops.filter((stop) => stop.area === area).map((stop) => stop[axis]);
    for (const list of [along("header", "x"), along("bar", "x")]) {
      expect(list.length).toBeGreaterThan(1);
      expect(list).toEqual(list.toSorted((a, b) => a - b));
    }
    const down = along("sidebar", "y");
    expect(down).toEqual(down.toSorted((a, b) => a - b));
    await expectNoHorizontalScroll(page);
  });

  test("tablet: the bar stays and the drawer holds the admin groups only", async ({ page }) => {
    await chooseMixed(page);
    await page.setViewportSize({ width: 820, height: 1100 });
    await page.goto("/servers");
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
    expect(await names(bar(page))).toEqual(EVERYDAY);
    await expect(side(page)).toBeHidden();
    await expectNoHorizontalScroll(page);
    await page.getByRole("button", { name: "Open navigation" }).press("Enter");
    const drawer = page.getByRole("dialog", { name: "Navigation" });
    await openAllNavGroups(drawer.getByRole("navigation"));
    const inDrawer = await names(drawer.getByRole("navigation"));
    expect(inDrawer).toContain("Nodes");
    expect(inDrawer.filter((name) => EVERYDAY.includes(name))).toEqual([]);
    await page.keyboard.press("Escape");
    await expect(page.getByRole("button", { name: "Open navigation" })).toBeFocused();
  });

  // 720 px are 1440 px at 200 % zoom.
  for (const width of [320, 720]) {
    test(`${width} px: one drawer holds everything`, async ({ page }) => {
      await chooseMixed(page);
      await page.setViewportSize({ width, height: 640 });
      await page.goto("/servers");
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await expect(bar(page)).toBeHidden();
      await expect(side(page)).toBeHidden();
      await expectNoHorizontalScroll(page);
      await page.getByRole("button", { name: "Open navigation" }).press("Enter");
      const nav = page.getByRole("dialog", { name: "Navigation" }).getByRole("navigation");
      await openAllNavGroups(nav);
      const inDrawer = await names(nav);
      expect(inDrawer.slice(0, 4)).toEqual(EVERYDAY);
      expect(inDrawer).toContain("Nodes");
      expect(new Set(inDrawer).size).toBe(inDrawer.length);
    });
  }

  for (const colorScheme of ["light", "dark"] as const) {
    test(`axe: both bars, the drawer and icon buttons (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await page.setViewportSize({ width: 1280, height: 900 });
      await choose(page, async (display) => {
        await display.getByRole("radio", { name: "Top bar and sidebar" }).check();
        await display.getByLabel("Button style").selectOption("icon_button");
      });
      await expectNoAxeViolations(page);
      await page.goto("/admin/nodes");
      await page.getByRole("button", { name: "Add a node" }).focus();
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await expectNoAxeViolations(page);
      await page.setViewportSize({ width: 820, height: 1100 });
      await page.getByRole("button", { name: "Open navigation" }).press("Enter");
      await expect(page.getByRole("dialog", { name: "Navigation" })).toBeVisible();
      await expectNoAxeViolations(page);
    });
  }
});

// Task: TASK-0600 AC-02
test("a full load paints the saved shell at once, without a jump", async ({ page }) => {
  await page.setViewportSize({ width: 1920, height: 1000 });
  await choose(page, async (display) => {
    await display.getByRole("radio", { name: "Top bar and sidebar" }).check();
    await display.getByLabel("Content width").selectOption("narrow");
    await display.getByLabel("Button style").selectOption("icon_button");
  });
  // A new device: nothing is remembered, so the values must come from the account.
  await page.evaluate(() => {
    for (const key of Object.keys(window.localStorage)) {
      if (/^halvo\.(navigation|content-width|button-style)\./.test(key)) {
        window.localStorage.removeItem(key);
      }
    }
  });
  await page.addInitScript(() => {
    const record = { shift: 0, shells: [] as string[] };
    Object.defineProperty(window, "__shell", { value: record });
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries() as (PerformanceEntry & {
        value: number;
        hadRecentInput: boolean;
      })[]) {
        if (!entry.hadRecentInput) record.shift += entry.value;
      }
    }).observe({ type: "layout-shift", buffered: true });
    new MutationObserver(() => {
      const root = document.querySelector<HTMLElement>("[data-navigation]");
      if (root === null) return;
      const { navigation, contentWidth, buttonStyle } = root.dataset;
      const value = `${navigation} ${contentWidth} ${buttonStyle}`;
      if (value !== record.shells.at(-1)) record.shells.push(value);
    }).observe(document, { subtree: true, childList: true, attributes: true });
  });
  await page.goto("/admin/nodes");
  await expect(page.getByRole("button", { name: "Add a node" })).toBeVisible();
  await page.waitForLoadState("networkidle");
  const record = await page.evaluate(
    () => (window as unknown as { __shell: { shift: number; shells: string[] } }).__shell,
  );
  expect(record.shells).toEqual(["mixed narrow icon_button"]);
  expect(record.shift).toBeLessThan(0.1);
});

// Task: TASK-0600 AC-01
test("each content width takes its share of a large screen and nothing changes on a phone", async ({
  page,
}) => {
  const widths: Record<string, number> = {};
  const phone: Record<string, number> = {};
  for (const value of ["default", "narrow", "wide", "full"]) {
    await page.setViewportSize({ width: 2560, height: 1000 });
    // "default" is what the account has, so only the others are a change to save.
    if (value === "default") await page.goto(PREFERENCES);
    else {
      await choose(page, async (display) => {
        await display.getByLabel("Content width").selectOption(value);
      });
    }
    // The dashboard has a grid of its own and follows too.
    await page.goto(value === "default" ? "/admin?mock=servers" : "/admin");
    const heading = page.getByRole("heading", { level: 1 });
    await expect(heading).toBeVisible();
    await expect(shell(page)).toHaveAttribute("data-content-width", value);
    const content = page.locator('[data-shell="content"]');
    const inner = page.locator('main [class*="card-row"]').first();
    widths[value] = Math.round((await inner.boundingBox())?.width ?? 0);
    await page.setViewportSize({ width: 390, height: 844 });
    phone[value] = Math.round((await content.boundingBox())?.width ?? 0);
    await expectNoHorizontalScroll(page);
  }
  expect(widths.narrow).toBe(1024);
  expect(widths.default).toBe(1600);
  expect(widths.wide).toBe(1920);
  expect(widths.full).toBeGreaterThan(2000);
  expect(new Set(Object.values(phone)).size).toBe(1);
});

// Task: TASK-0600 AC-01
test.describe("icon only", () => {
  test("a button keeps its name and shows its label for pointer and keyboard", async ({ page }) => {
    await chooseIconOnly(page);
    await page.goto("/admin/nodes");
    const add = page.getByRole("button", { name: "Add a node", exact: true });
    await expect(add).toBeVisible();
    await expect(add).toHaveCSS("font-size", "0px");
    const size = await add.boundingBox();
    expect(size?.width ?? 0).toBeLessThanOrEqual(44);
    expect(size?.height ?? 0).toBeGreaterThanOrEqual(40);

    await add.hover();
    await expect(label(page)).toHaveText("Add a node");
    // The pointer may move onto the label (WCAG 1.4.13); away from both it goes.
    await label(page).hover();
    await expect(label(page)).toBeVisible();
    await page.mouse.move(700, 600);
    await expect(label(page)).toHaveCount(0);

    await add.focus();
    await page.keyboard.press("Shift+Tab");
    await page.keyboard.press("Tab");
    await expect(add).toBeFocused();
    await expect(label(page)).toHaveText("Add a node");
    await page.keyboard.press("Escape");
    await expect(label(page)).toHaveCount(0);
    await expect(add).toBeFocused();
    // In the dialog every button has its label.
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog");
    await expect(dialog).toBeVisible();
    const sizes = await dialog
      .getByRole("button")
      .evaluateAll((buttons) => buttons.map((button) => getComputedStyle(button).fontSize));
    expect(sizes).not.toContain("0px");
  });

  // Firefox takes the focused button off the page without a focusout.
  test("a label goes when the page of its button is left with the keyboard", async ({ page }) => {
    await chooseIconOnly(page);
    await page.goto("/servers");
    const nav = page.getByRole("navigation", { name: "Main", exact: true });
    await openAllNavGroups(nav);
    await nav.getByRole("link", { name: "Nodes", exact: true }).click();
    const add = page.getByRole("button", { name: "Add a node", exact: true });
    await add.focus();
    await page.keyboard.press("Shift+Tab");
    await page.keyboard.press("Tab");
    await expect(label(page)).toHaveText("Add a node");
    await page.goBack();
    await expect(page).toHaveURL(/\/servers$/);
    await expect(add).toHaveCount(0);
    await expect(label(page)).toHaveCount(0);
  });

  test("links that look like buttons follow; dangerous and power actions do not", async ({
    page,
  }) => {
    await chooseIconOnly(page);
    await page.goto("/admin/servers");
    const create = page.getByRole("link", { name: "Create server" });
    await expect(create).toHaveCSS("font-size", "0px");
    // At the edge of the window its label still fits on one line.
    await create.hover();
    await expect(label(page)).toHaveText("Create server");
    expect((await label(page).boundingBox())?.height).toBeLessThan(40);
    // The count of active filters is no label: it stays.
    const filters = page.getByRole("button", { name: /^Filters/ });
    await expect(filters).toHaveCSS("font-size", "0px");
    // A button at work says so in its text.
    await filters.evaluate((button) => button.setAttribute("aria-busy", "true"));
    await expect(filters).not.toHaveCSS("font-size", "0px");
    await page.goto("/servers/srv_01jd0000000000000000000001");
    for (const name of ["Restart", "Stop"]) {
      const button = page.locator("[data-power-toggle]").getByRole("button", { name });
      await expect(button).toBeVisible();
      await expect(button).not.toHaveCSS("font-size", "0px");
    }
    // The mock panel has mounts in this scenario only.
    await chooseIconOnly(page, "/account/preferences?mock=transfers");
    await page.goto("/admin/mounts/mnt_01jd0000000000000000000001");
    const remove = page.getByRole("button", { name: "Delete mount" });
    await expect(remove).toBeVisible();
    await expect(remove).not.toHaveCSS("font-size", "0px");
  });

  test("a device without a hover keeps the labels", async ({ browser, baseURL }) => {
    const context = await browser.newContext({
      ...(baseURL === undefined ? {} : { baseURL }),
      viewport: { width: 390, height: 844 },
      hasTouch: true,
      isMobile: true,
    });
    const page = await context.newPage();
    await chooseIconOnly(page);
    await page.goto("/admin/nodes");
    await expect(shell(page)).toHaveAttribute("data-button-style", "icon_button");
    await expect(page.getByRole("button", { name: "Add a node" })).not.toHaveCSS(
      "font-size",
      "0px",
    );
    await context.close();
  });
});

// Task: TASK-0600 AC-01
test("a sign-in starts in the admin area, but a page asked for wins", async ({ page }) => {
  await page.goto(PREFERENCES);
  await page.getByRole("switch", { name: "Start in the admin area" }).press("Space");
  const unsaved = page.getByRole("region", { name: "Unsaved changes" });
  await unsaved.getByRole("button", { name: "Save" }).press("Enter");
  await expect(unsaved).toHaveCount(0);
  const signOut = async () => {
    await page.getByRole("button", { name: /^User menu/ }).press("Enter");
    await page.getByRole("menuitem", { name: "Sign out" }).press("Enter");
    await expect(page).toHaveURL(/\/login$/);
  };
  const signIn = async () => {
    await page.getByLabel("Username or email address").fill("admin");
    await page.getByLabel("Password").fill(MOCK_PASSWORD);
    await page.keyboard.press("Enter");
  };
  await signOut();
  await signIn();
  await expect(page).toHaveURL(/\/admin$/);
  await signOut();
  await page.goto("/account/security");
  await expect(page).toHaveURL(/\/login\?next=/);
  await signIn();
  await expect(page).toHaveURL(/\/account\/security$/);
});

test.describe("reflow at 320 CSS px with German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  // Task: TASK-0600 AC-01
  test("icon buttons and both bars do not scroll horizontally", async ({ page }) => {
    await page.goto(PREFERENCES);
    const display = page.getByRole("region", { name: "Darstellung", exact: true });
    await display.getByRole("radio", { name: "Obere Leiste und Seitenleiste" }).check();
    await display.getByLabel("Darstellung der Schaltflächen").selectOption("icon_button");
    await expectNoHorizontalScroll(page);
    await page.getByRole("button", { name: "Speichern" }).press("Enter");
    await expect(shell(page)).toHaveAttribute("data-button-style", "icon_button");
    for (const path of ["/account/preferences", "/admin/servers", "/admin/nodes"]) {
      await page.goto(path);
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await expectNoHorizontalScroll(page);
    }
  });
});
