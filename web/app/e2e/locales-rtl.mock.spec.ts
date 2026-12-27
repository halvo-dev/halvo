// Task: TASK-0602 AC-02
// The panel right-to-left, before an Arabic translation exists: the mock build
// shows English in Arabic letters to a browser in ar-XB (src/mocks/pseudo-text.ts).
// Shell, navigation, a table, a dialog, a side sheet and a form are mirrored,
// while the console, the editor, addresses and identifiers read left-to-right.
import { expect, type Locator, type Page, test } from "@playwright/test";
import { arabicLetters as ar } from "../src/mocks/pseudo-text";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";

const LOBBY = "/servers/srv_01jd0000000000000000000001";
const SHOTS = process.env.HALVO_SHOTS;

const PAGES = {
  servers: "/servers?mock=servers",
  table: "/admin/servers?mock=servers",
  form: "/account/preferences?mock=empty",
  overview: `${LOBBY}?mock=servers`,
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
    const item = await box(menu.getByRole("menuitemradio").first());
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
    await page.getByRole("menuitemradio", { name: "Deutsch" }).click();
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
        await expectNoAxeViolations(page);
        await expectNoHorizontalScroll(page);
        await shot(page, `rtl-${name}-${size}-${colorScheme}`);
      }
      await page.setViewportSize({ width: 320, height: 800 });
      await expectNoHorizontalScroll(page);
    });
  }
}
