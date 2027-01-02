// Task: TASK-0602 AC-02, TASK-0676 AC-02, AC-03
// The panel right-to-left in every text, translated or not: the mock build
// shows English in Arabic letters to a browser in ar-XB (src/mocks/pseudo-text.ts).
// Shell, navigation, a table, a dialog, a side sheet and a form are mirrored,
// while the console, the editor, addresses and identifiers read left-to-right.
import { expect, type Locator, type Page, test } from "@playwright/test";
import { arabicLetters as ar } from "../src/mocks/pseudo-text";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { chooseLanguage } from "./helpers";

const LOBBY = "/servers/srv_01jd0000000000000000000001";
const NODE = "/admin/nodes/node_01jd0000000000000000000001";
const SHOTS = process.env.HALVO_SHOTS;

const PAGES = {
  servers: "/servers?mock=servers",
  table: "/admin/servers?mock=servers",
  form: "/account/preferences?mock=empty",
  // With the console.
  overview: `${LOBBY}?mock=servers`,
  files: `${LOBBY}/files?mock=servers`,
  backups: `${LOBBY}/backups?mock=servers`,
  node: `${NODE}?mock=servers`,
  ports: `${NODE}?tab=ports&mock=servers`,
  dashboard: "/admin?mock=servers",
  "admin-tabs": "/admin/eggs/egg_01jd0000000000000000000003?tab=files&mock=servers",
};

async function box(locator: Locator) {
  const rect = await locator.boundingBox();
  if (rect === null) throw new Error("the element has no box");
  return { ...rect, end: rect.x + rect.width };
}

async function shot(page: Page, name: string) {
  if (SHOTS === undefined) return;
  await waitForAnimations(page);
  await page.screenshot({ path: `${SHOTS}/${name}.png` });
}

async function open(page: Page, path: string) {
  await page.goto(path);
  await expect(page.getByRole("heading", { level: 1 }).first()).toBeVisible();
  await expect(page.locator("html")).toHaveAttribute("dir", "rtl");
  await expect(page.locator("html")).toHaveAttribute("lang", "ar-XB");
  await expect(page.locator("main [data-slot=skeleton]")).toHaveCount(0);
}

test.use({ locale: "ar-XB" });

test.describe("desktop", () => {
  const width = 1280;
  test.use({ viewport: { width, height: 800 } });

  test("the shell and the navigation start at the right", async ({ page }) => {
    await open(page, PAGES.servers);
    const panel = page.getByRole("complementary", { name: ar("Sidebar") });
    const sidebar = await box(panel);
    const main = await box(page.getByRole("main"));
    expect(sidebar.end).toBe(width);
    expect(main.end).toBeLessThanOrEqual(sidebar.x);
    // The icon of an entry stands at the right of its name.
    const entry = page.getByRole("link", { name: ar("Dashboard"), exact: true }).first();
    const icon = await box(entry.locator("svg").first());
    const link = await box(entry);
    expect(link.end - icon.end).toBeLessThan(icon.x - link.x);
    // A name in Latin letters stands at the right, above the role.
    const name = panel.getByText("admin", { exact: true });
    await expect(name).toHaveCSS("text-align", "right");
    // The account menu opens and moves with the arrow keys of the direction.
    await page.locator("[data-account-block]:visible").click();
    const menu = page.getByRole("menu");
    await expect(menu).toBeVisible();
    const item = await box(menu.getByRole("menuitem").first());
    const surface = await box(menu);
    expect(surface.end).toBeLessThanOrEqual(width);
    expect(item.end).toBeLessThanOrEqual(surface.end);
    await shot(page, "rtl-account-menu-desktop");
  });

  test("a table starts at the right, its numbers end at the left", async ({ page }) => {
    await open(page, PAGES.table);
    const table = page.getByRole("table").first();
    const heads = table.getByRole("columnheader");
    const first = await box(heads.first());
    const last = await box(heads.last());
    expect(first.x).toBeGreaterThan(last.x);
    await expect(heads.first()).toHaveCSS("text-align", "start");
    await expect(heads.first()).toHaveCSS("direction", "rtl");
    // Heads that say nothing about their side stand over their cells, not centred.
    await open(page, PAGES.files);
    const permissions = page.getByRole("columnheader", { name: ar("Permissions") });
    await expect(permissions).toHaveCSS("text-align", "start");
    const mode = page.getByRole("cell", { name: "0755", exact: true }).first();
    expect((await box(permissions)).end).toBeCloseTo((await box(mode)).end, 0);
  });

  test("a dialog and a side sheet are mirrored and close with Escape", async ({ page }) => {
    await open(page, `${LOBBY}/databases?mock=servers`);
    await page.getByRole("button", { name: ar("Create database"), exact: true }).click();
    const dialog = page.getByRole("dialog");
    await waitForAnimations(page);
    const title = await box(dialog.getByRole("heading").first());
    const surface = await box(dialog);
    expect(surface.end - title.end).toBeLessThan(40);
    await expectNoAxeViolations(page);
    await shot(page, "rtl-dialog-desktop");
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);

    await open(page, `/admin/servers/srv_01jd0000000000000000000001?tab=startup&mock=servers`);
    await page.getByRole("button", { name: ar("Edit resources"), exact: true }).click();
    const sheet = page.getByRole("dialog");
    await waitForAnimations(page);
    // The sheet comes from the end of the line: the left.
    expect((await box(sheet)).x).toBe(0);
    await expectNoAxeViolations(page);
    await shot(page, "rtl-sheet-desktop");
    await page.keyboard.press("Escape");
    await expect(sheet).toHaveCount(0);
  });

  test("labels and controls of a form start at the right", async ({ page }) => {
    await open(page, PAGES.form);
    const control = page.getByRole("combobox", { name: ar("Units for memory and disk sizes") });
    const label = page.getByText(ar("Units for memory and disk sizes"), { exact: true }).first();
    // Both share the right edge; the control ends before the card does.
    expect((await box(label)).end).toBeCloseTo((await box(control)).end, 0);
    expect((await box(label)).x).toBeLessThan((await box(control)).x);
  });

  test("switching to German turns the page around without a reload", async ({ page }) => {
    await open(page, PAGES.servers);
    await page.evaluate(() => {
      document.body.dataset.sameDocument = "yes";
    });
    await page.locator("[data-account-block]:visible").click();
    await chooseLanguage(page, "Deutsch");
    await expect(page.locator("html")).toHaveAttribute("dir", "ltr");
    await expect(page.locator("html")).toHaveAttribute("lang", "de");
    await expect(page.locator("body")).toHaveAttribute("data-same-document", "yes");
    expect((await box(page.getByRole("complementary", { name: "Seitenleiste" }))).x).toBe(0);
  });

  test("console, editor, addresses and identifiers read left-to-right", async ({ page }) => {
    await open(page, PAGES.overview);
    const terminal = page.locator(".xterm").first();
    await expect(terminal).toBeVisible();
    await expect(terminal).toHaveCSS("direction", "ltr");
    for (const mono of await page.locator("main .font-mono:visible, main code:visible").all()) {
      await expect(mono).toHaveCSS("direction", "ltr");
    }
    await shot(page, "rtl-console-desktop");
    await open(page, `${LOBBY}/files/edit?path=server.properties&mock=servers`);
    const editor = page.locator(".cm-editor").first();
    await expect(editor).toBeVisible();
    await expect(editor.locator(".cm-content")).toHaveCSS("direction", "ltr");
    await shot(page, "rtl-editor-desktop");
  });

  test("the way back stands before the name of a server", async ({ page }) => {
    await open(page, PAGES.overview);
    const back = await box(page.getByRole("link", { name: ar("Back to servers"), exact: true }));
    const name = await box(page.getByRole("heading", { level: 1 }));
    expect(back.x).toBeGreaterThan(name.end);
    expect(back.x - name.end).toBeLessThan(120);
    expect(back.end).toBeLessThanOrEqual((await box(page.getByRole("main"))).end);
  });

  test("a size reads value, limit, unit after number", async ({ page }) => {
    await open(page, PAGES.servers);
    const memory = page.locator("table [data-usage=memory] > span:has-text('/')").first();
    // The place of each word on the screen, from the left.
    const words = await memory.evaluate((cell) => {
      const found: { text: string; x: number }[] = [];
      const walker = document.createTreeWalker(cell, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        for (const match of (node.textContent ?? "").matchAll(/[\w.,]+|\//g)) {
          const range = document.createRange();
          range.setStart(node, match.index);
          range.setEnd(node, match.index + match[0].length);
          if (range.getBoundingClientRect().width > 1) {
            found.push({ text: match[0], x: range.getBoundingClientRect().left });
          }
        }
      }
      return found.sort((a, b) => a.x - b.x).map((word) => word.text);
    });
    expect(words.join(" ")).toMatch(/^[\d.,]+ [KMGT]iB \/ [\d.,]+ [KMGT]iB$/);
  });

  test("the search icon of the console stands in the space before the text", async ({ page }) => {
    await open(page, PAGES.overview);
    const find = page.locator("[data-console-find]");
    const field = await box(find);
    const icon = await box(find.locator("xpath=..").locator("svg"));
    expect(field.end - icon.end).toBeGreaterThan(0);
    expect(field.end - icon.x).toBeLessThanOrEqual(
      Number.parseFloat(await find.evaluate((input) => getComputedStyle(input).paddingRight)),
    );
  });

  test("the arrow keys follow the direction in the console toolbar and the tabs", async ({
    page,
  }) => {
    await open(page, PAGES.overview);
    const toolbar = page.getByRole("toolbar", { name: ar("Console view") });
    const all = toolbar.getByRole("button", { name: ar("All"), exact: true });
    const warnings = toolbar.getByRole("button", { name: ar("Warnings") });
    expect((await box(warnings)).end).toBeLessThanOrEqual((await box(all)).x);
    await all.focus();
    await page.keyboard.press("ArrowLeft");
    await expect(warnings).toBeFocused();
    await page.keyboard.press("ArrowRight");
    await expect(all).toBeFocused();

    await open(page, PAGES.node);
    const tabs = page.getByRole("tablist").first().getByRole("tab");
    await tabs.first().focus();
    await page.keyboard.press("ArrowLeft");
    await expect(tabs.nth(1)).toBeFocused();
    await page.keyboard.press("ArrowRight");
    await expect(tabs.first()).toBeFocused();
  });
});

test.describe("phone", () => {
  test.use({ viewport: { width: 390, height: 844 } });

  test("the navigation drawer comes from the right", async ({ page }) => {
    await open(page, PAGES.servers);
    await page.getByRole("button", { name: ar("Open navigation") }).click();
    const drawer = page.getByRole("dialog", { name: ar("Navigation") });
    await waitForAnimations(page);
    const rect = await box(drawer);
    expect(rect.end).toBe(390);
    expect(rect.x).toBeGreaterThan(0);
    await expectNoAxeViolations(page);
    await shot(page, "rtl-drawer-phone");
    await page.keyboard.press("Escape");
    await expect(drawer).toHaveCount(0);
  });

  test("the current tab of a server stays clear of the fade", async ({ page }) => {
    for (const path of [PAGES.overview, PAGES.files, PAGES.backups]) {
      await open(page, path);
      const list = page.getByRole("navigation", { name: ar("Server sections") }).locator("ul");
      const current = list.locator("[data-status=active]");
      await expect(current).toBeInViewport({ ratio: 1 });
      const row = await box(list);
      const tab = await box(current);
      // 40 px fade at the start (right) and at the end (left), where tabs are hidden.
      const start = (await list.getAttribute("data-more-start")) === null ? 0 : 40;
      const end = (await list.getAttribute("data-more-end")) === null ? 0 : 40;
      expect(tab.end).toBeLessThanOrEqual(row.end - start + 1);
      expect(tab.x).toBeGreaterThanOrEqual(row.x + end - 1);
      if (start === 0 && end > 0) {
        // 270deg is "to left": the fade lies on the side that has more tabs.
        await expect(list).toHaveCSS("mask-image", /^linear-gradient\((?:270deg|to left), .*calc/);
      }
    }
  });

  test("the current one of many admin tabs is scrolled into view", async ({ page }) => {
    await open(page, "/admin/eggs/egg_01jd0000000000000000000003?tab=files&mock=servers");
    const list = page.getByRole("tablist").first();
    // The row is longer than the screen, and opened at its start (scrollLeft 0).
    await expect.poll(() => list.evaluate((row) => row.scrollLeft)).toBeLessThan(0);
    const row = await box(list);
    const tab = await box(list.locator("[aria-selected=true]"));
    expect(tab.x).toBeGreaterThanOrEqual(row.x - 1);
    expect(tab.end).toBeLessThanOrEqual(row.end + 1);
  });
});

for (const [name, path] of Object.entries(PAGES)) {
  for (const colorScheme of ["light", "dark"] as const) {
    test(`${name} has no axe violations and no page scroll (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      for (const [size, width, height] of [
        ["desktop", 1280, 800],
        ["phone", 390, 844],
      ] as const) {
        await page.setViewportSize({ width, height });
        await open(page, path);
        if (name === "overview") await expect(page.locator(".xterm").first()).toBeVisible();
        if (name === "admin-tabs") await expect(page.getByRole("tablist").first()).toBeVisible();
        await expectNoAxeViolations(page);
        await expectNoHorizontalScroll(page);
        await shot(page, `rtl-${name}-${size}-${colorScheme}`);
      }
      await page.setViewportSize({ width: 320, height: 800 });
      await expectNoAxeViolations(page);
      await expectNoHorizontalScroll(page);
      await shot(page, `rtl-${name}-320-${colorScheme}`);
    });
  }
}
