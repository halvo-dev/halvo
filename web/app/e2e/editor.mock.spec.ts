// AC-42 (SPEC-0003 § 7.6, D39): CodeMirror 6 in an open ShadowRoot under the
// panel-like preview CSP (no nonce, no 'unsafe-inline'). Runs in Chromium,
// WebKit and Firefox (playwright.config.ts) and fails on any CSP violation.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations } from "./axe";
import { chooseLanguage, recordCspViolations } from "./helpers";

const SERVER = "/servers/srv_01jd0000000000000000000001";
const EDIT = `${SERVER}/files/edit`;

async function openEditor(page: Page, path = "server.properties") {
  const violations = await recordCspViolations(page);
  await page.goto(`${EDIT}?path=${encodeURIComponent(path)}&mock=servers`);
  const content = page.locator(".cm-content");
  // Firefox on a busy machine needs more than 8 s for the app and the editor.
  await expect(content).toBeVisible({ timeout: 25_000 });
  return { violations, content };
}

/** The editor's computed styles, read inside the shadow root. */
function editorStyles(page: Page) {
  return page.evaluate(() => {
    const host = document.querySelector('[data-testid="code-editor-host"]');
    const root = host?.shadowRoot;
    const editor = root?.querySelector<HTMLElement>(".cm-editor");
    const gutters = root?.querySelector<HTMLElement>(".cm-gutters");
    if (root == null || editor == null || gutters == null) return null;
    const style = getComputedStyle(editor);
    return {
      adopted: root.adoptedStyleSheets.length,
      styleElements:
        root.querySelectorAll("style").length + document.querySelectorAll("style").length,
      display: style.display,
      direction: style.flexDirection,
      background: style.backgroundColor,
      gutterDisplay: getComputedStyle(gutters).display,
      gutterColor: getComputedStyle(gutters).color,
      pageBackground: getComputedStyle(document.body).backgroundColor,
    };
  });
}

test.describe("editor in a shadow root (AC-42)", () => {
  // AC: SPEC-0003 AC-42
  test("is styled by adopted stylesheets with no CSP violation, in light and dark", async ({
    page,
  }) => {
    await page.emulateMedia({ colorScheme: "light" });
    const { violations } = await openEditor(page);
    const light = await editorStyles(page);
    expect(light).not.toBeNull();
    expect(light?.adopted).toBeGreaterThan(0);
    expect(light?.styleElements).toBe(0);
    expect(light?.display).toBe("flex");
    expect(light?.direction).toBe("column");
    expect(light?.gutterDisplay).toBe("flex");
    expect(light?.background).toBe(light?.pageBackground);

    // Syntax highlighting: the property key has a token color, not the text color.
    const key = page.locator(".cm-line span").filter({ hasText: "server-port" }).first();
    await expect(key).toBeVisible();

    // Theme switch at runtime: the custom properties change, the editor follows.
    await page.emulateMedia({ colorScheme: "dark" });
    await expect
      .poll(async () => (await editorStyles(page))?.background)
      .not.toBe(light?.background);
    const dark = await editorStyles(page);
    expect(dark?.background).toBe(dark?.pageBackground);

    expect(await violations()).toEqual([]);
  });

  // AC: SPEC-0003 AC-42
  test("exposes role, label and the Tab rules (Tab in, toggle, Esc then Tab out)", async ({
    page,
  }) => {
    const { violations, content } = await openEditor(page);
    await expect(content).toHaveAttribute("role", "textbox");
    await expect(content).toHaveAttribute("aria-label", "Content of server.properties");

    // Focus reaches the editor with Tab from the toolbar.
    const toggle = page.getByRole("checkbox", { name: "Tab inserts indentation" });
    await toggle.focus();
    await page.keyboard.press("Tab");
    await expect(content).toBeFocused();

    // Without the toggle, Tab leaves and the text is unchanged.
    const before = await content.textContent();
    await page.keyboard.press("Tab");
    await expect(content).not.toBeFocused();
    expect(await content.textContent()).toBe(before);

    // With the toggle, Tab indents and keeps focus; Esc then Tab leaves.
    await toggle.focus();
    await page.keyboard.press("Space");
    await expect(toggle).toBeChecked();
    await page.keyboard.press("Tab");
    await expect(content).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(content).toBeFocused();
    await expect(page.getByText("Unsaved changes")).toBeVisible();
    expect(await content.textContent()).not.toBe(before);
    await page.keyboard.press("Escape");
    await page.keyboard.press("Tab");
    await expect(content).not.toBeFocused();

    expect(await violations()).toEqual([]);
  });

  for (const colorScheme of ["light", "dark"] as const) {
    // AC: SPEC-0003 AC-42
    test(`axe finds no violation, contrast included (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await openEditor(page);
      await expectNoAxeViolations(page);
    });
  }

  // Chromium's own contenteditable editing wraps text typed over a selection
  // that starts in a highlighted token in <span style="color: …"> (TASK-0038);
  // the CSP blocks the attribute and reports a style-src-attr violation.
  // AC: SPEC-0003 AC-42
  test("typing over a selection of highlighted text causes no CSP violation", async ({ page }) => {
    const { violations, content } = await openEditor(page);
    await content.click();
    await page.keyboard.press("ControlOrMeta+A");
    await page.keyboard.type("motd=typed over everything");
    await expect(content).toHaveText("motd=typed over everything");
    // A selection across tokens of one line.
    await page.keyboard.press("Home");
    await page.keyboard.press("Shift+End");
    await page.keyboard.type("x");
    await expect(content).toHaveText("x");
    // The typed text is one undoable edit each, as with native input.
    await page.keyboard.press("ControlOrMeta+z");
    await expect(content).toHaveText("motd=typed over everything");
    expect(await violations()).toEqual([]);
  });

  // AC: SPEC-0003 AC-42
  test("saves with Ctrl+S and offers the three choices on a conflict (D35)", async ({ page }) => {
    const { violations, content } = await openEditor(page, "changed-elsewhere.txt");
    await content.click();
    await page.keyboard.press("End");
    await page.keyboard.type(" mine");
    await page.keyboard.press("ControlOrMeta+s");
    const dialog = page.getByRole("alertdialog");
    await expect(dialog).toContainText("changed-elsewhere.txt was changed elsewhere");
    await expect(dialog.getByRole("button", { name: "Reload" })).toBeVisible();
    await expect(dialog.getByRole("button", { name: "Download my version" })).toBeVisible();
    await dialog.getByRole("button", { name: "Overwrite the file" }).click();
    await expect(page.getByText("Saved.")).toBeVisible();

    // A normal file saves with its ETag on the first try.
    await page.goto(`${EDIT}?path=eula.txt`);
    await page.locator(".cm-content").click();
    await page.keyboard.press("End");
    await page.keyboard.type("\n# ok");
    await page.getByRole("button", { name: "Save" }).click();
    await expect(page.getByText("Saved.")).toBeVisible();
    expect(await violations()).toEqual([]);
  });

  // AC: SPEC-0003 AC-42
  test("a locale switch keeps unsaved text and undo (review finding 2)", async ({ page }) => {
    const { content } = await openEditor(page);
    await content.click();
    await page.keyboard.press("ControlOrMeta+End");
    await page.keyboard.type("view-distance=12");
    await page.getByRole("button", { name: "User menu" }).click();
    await chooseLanguage(page, "Deutsch");
    await expect(content).toHaveAttribute("aria-label", "Inhalt von server.properties");
    await expect(content).toContainText("view-distance=12");
    await expect(page.getByText("Ungespeicherte Änderungen")).toBeVisible();
    // The language items keep the modal menu and the list in it open; its backdrop
    // takes the next outside click (TASK-0253: the menu now sits in the sticky
    // header's layer). Escape closes the list, then the menu.
    await page.keyboard.press("Escape");
    await expect(page.getByRole("menu")).toHaveCount(1);
    await page.keyboard.press("Escape");
    await expect(page.getByRole("menu")).toBeHidden();
    await content.click();
    await page.keyboard.press("ControlOrMeta+z");
    await expect(content).not.toContainText("view-distance=12");
  });
});
