// TASK-0588 (files UI parity): the editor's language selector, the draft of a
// new file, the upload limit, a partial delete and the newer archive and pull
// options. The mock node answers like today's daemon; `mock-files=next`
// (src/mocks/files.ts) switches to one that has the newer options, so both the
// refusal and the success are driven. axe in light and dark, 320 CSS px, German.
import { expect, type Locator, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import {
  clickMenuItem,
  pressButton,
  recordCspViolations,
  unexpectedCspViolations,
} from "./helpers";

const FILES = "/servers/srv_01jd0000000000000000000001/files";
const SHOTS = process.env.TASK_0588_SHOTS;

async function openFiles(page: Page, node: "today" | "next") {
  await page.goto(`${FILES}?path=.&mock=parity&mock-files=${node}`);
  await expect(page.getByRole("table")).toBeVisible();
}

async function openEditor(page: Page, path: string, node: "today" | "next") {
  await page.goto(`${FILES}/edit?path=${encodeURIComponent(path)}&mock=parity&mock-files=${node}`);
  await expect(page.locator(".cm-content")).toBeVisible();
}

async function rowAction(page: Page, entry: string, item: string) {
  await page.getByRole("button", { name: `Actions for ${entry}` }).press("Enter");
  const menuItem = page.getByRole("menuitem", { name: item });
  await menuItem.focus();
  await page.keyboard.press("Enter");
}

async function openPull(page: Page) {
  await pressButton(page, "Upload");
  const item = page.getByRole("menuitem", { name: "From a URL" });
  await item.focus();
  await page.keyboard.press("Enter");
  const pull = page.getByRole("dialog", { name: "Download a file from a URL" });
  // The dialog starts in the address field; keys pressed before that are lost.
  await expect(pull.getByLabel("File address (URL)")).toBeFocused();
  return pull;
}

/** The state in light and dark: no axe finding, and the pictures of the review if asked for. */
async function check(page: Page, name: string, show?: Locator) {
  const size = page.viewportSize();
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme });
    await expectNoAxeViolations(page);
    if (SHOTS === undefined) continue;
    for (const width of [1280, 390]) {
      await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
      await show?.scrollIntoViewIfNeeded();
      await page.screenshot({ path: `${SHOTS}/${name}-${width}-${colorScheme}.png` });
    }
    if (size !== null) await page.setViewportSize(size);
  }
  await page.setViewportSize({ width: 320, height: 640 });
  await expectNoHorizontalScroll(page);
  if (size !== null) await page.setViewportSize(size);
}

// Task: TASK-0588 AC-01
test("the language follows the file name and the selector overrides it", async ({ page }) => {
  const violations = await recordCspViolations(page);
  await openEditor(page, "server.properties", "today");
  const select = page.getByLabel("Language");
  await expect(select).toHaveValue("auto");
  await expect(select.locator("option:checked")).toHaveText("Automatic (Properties)");
  const tokens = page.locator(".cm-line span");
  await expect(tokens.filter({ hasText: "server-port" }).first()).toBeVisible();
  await select.selectOption({ label: "Plain text" });
  await expect(tokens).toHaveCount(0);
  await select.selectOption({ label: "Shell" });
  await expect(tokens.first()).toBeVisible();
  await check(page, "editor-language");

  // Another file starts with its own language; this one keeps the choice.
  await page.getByRole("link", { name: "Back to the folder" }).click();
  await page.getByRole("link", { name: "ops.json" }).click();
  await expect(select.locator("option:checked")).toHaveText("Automatic (JSON)");
  await page.getByRole("link", { name: "Back to the folder" }).click();
  await page.getByRole("link", { name: "server.properties" }).click();
  await expect(select).toHaveValue("shell");
  expect(unexpectedCspViolations(await violations())).toEqual([]);
});

// Task: TASK-0588 AC-02
test("a new file's text comes back after a reload and can be discarded", async ({ page }) => {
  // The browser's own "leave this page?" question of the unsaved text.
  page.on("dialog", (dialog) => void dialog.accept());
  await openEditor(page, "new-plugin.yml", "next");
  const content = page.locator(".cm-content");
  await content.click();
  await page.keyboard.type("enabled: true");
  await expect(page.getByText(/this browser keeps a copy of the new file/)).toBeVisible();
  await page.reload();

  await expect(page.getByText("There is an unsaved version of this file")).toBeVisible();
  await expect(content).toHaveText("");
  await check(page, "editor-draft");
  await page.getByRole("button", { name: "Restore" }).press("Enter");
  await expect(content).toHaveText("enabled: true");
  await expect(content).toBeFocused();
  await expect(page.getByText("Unsaved changes")).toBeVisible();

  // The files page offers it too.
  await page.goto(FILES);
  await expect(page.getByText("Your new file new-plugin.yml was not saved")).toBeVisible();
  await check(page, "files-draft");
  await page.getByRole("link", { name: "Continue editing" }).press("Enter");
  // The files page has a "Discard" too and stays until the editor is loaded.
  await expect(page.getByText("There is an unsaved version of this file")).toBeVisible();
  await page.getByRole("button", { name: "Discard" }).press("Enter");
  await expect(page.getByText("There is an unsaved version of this file")).toHaveCount(0);
  await expect(content).toBeFocused();
  await page.reload();
  await expect(content).toBeVisible();
  await expect(page.getByText("There is an unsaved version of this file")).toHaveCount(0);
});

// Task: TASK-0588 AC-02
test("a kept text is gone after signing out", async ({ page }) => {
  await openEditor(page, "new-plugin.yml", "next");
  const kept = () =>
    page.evaluate(
      () => Object.keys(localStorage).filter((key) => key.startsWith("halvo.files.drafts.")).length,
    );
  await page.locator(".cm-content").click();
  await page.keyboard.type("enabled: true");
  await expect.poll(kept).toBe(1);
  page.on("dialog", (dialog) => void dialog.accept());
  await pressButton(page, /Account menu|admin/);
  await page.getByRole("menuitem", { name: "Sign out" }).click();
  await expect(page).toHaveURL(/\/login/);
  await expect.poll(kept).toBe(0);
});

// Task: TASK-0588 AC-02
test("signing out in another tab stops an open editor from keeping text", async ({ page }) => {
  await openEditor(page, "new-plugin.yml", "next");
  const other = await page.context().newPage();
  await other.goto(`${FILES}?path=.&mock=parity`);
  await pressButton(other, /Account menu|admin/);
  await other.getByRole("menuitem", { name: "Sign out" }).click();
  await expect(other).toHaveURL(/\/login/);
  await page.locator(".cm-content").click();
  await page.keyboard.type("enabled: true");
  await expect(page.getByText(/You signed out, so this browser keeps no copy/)).toBeVisible();
  const kept = await page.evaluate(() =>
    Object.keys(localStorage).filter((key) => key.startsWith("halvo.files.")),
  );
  expect(kept).toEqual([]);
});

// Task: TASK-0588 AC-03
test("files above the node's limit are named before anything is sent", async ({ page }) => {
  await openFiles(page, "next");
  await expect(page.getByText(/^At most 2.* per file\.$/)).toBeVisible();
  const puts: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "PUT")
      puts.push(new URL(request.url()).searchParams.get("path") ?? "");
  });
  await page.locator("input[type=file]:not([webkitdirectory])").setInputFiles([
    { name: "world.zip", mimeType: "application/zip", buffer: Buffer.alloc(3 * 1024 * 1024) },
    { name: "readme.md", mimeType: "text/plain", buffer: Buffer.from("hi") },
  ]);
  const alert = page.getByRole("alert").filter({ hasText: "Some items were not uploaded" });
  await expect(alert).toContainText("Larger than the limit of 2");
  await expect(alert).toContainText(/world\.zip \(3(\.1)? Mi?B\)/);
  await expect(page.getByRole("link", { name: "readme.md" })).toBeVisible();
  expect(puts).toEqual(["readme.md"]);
  await check(page, "upload-limit");
});

// Task: TASK-0588 AC-03
// AC: SPEC-0014 AC-15
test("a partial delete lists what the egg kept", async ({ page }) => {
  await openFiles(page, "next");
  await rowAction(page, "modpack", "Delete");
  await pressButton(page, "Delete entry");
  const alert = page.getByRole("alert").filter({ hasText: "Not everything was deleted" });
  await expect(alert).toContainText("modpack: 2 entries were deleted, 2 were kept");
  await expect(alert.getByRole("region", { name: "Kept files" }).getByRole("listitem")).toHaveText([
    "modpack/license.key",
    "modpack/config/server.lock",
  ]);
  await check(page, "partial-delete");
});

// Task: TASK-0588 AC-03
test("today's node: a delete that stopped does not call the rest protected", async ({ page }) => {
  await openFiles(page, "today");
  await rowAction(page, "modpack", "Delete");
  await pressButton(page, "Delete entry");
  const alert = page.getByRole("alert").filter({ hasText: "Not everything was deleted" });
  await expect(alert).toContainText("modpack: 1 entry was deleted. Then the deletion stopped");
  await expect(alert.getByRole("region", { name: "Still there" }).getByRole("listitem")).toHaveText(
    ["modpack/license.key", "modpack/config/server.lock", "modpack/config/settings.toml"],
  );
  await check(page, "stopped-delete");
});

// Task: TASK-0588 AC-04
test("today's node: a refused format or merge says so and nothing starts", async ({ page }) => {
  await openFiles(page, "today");
  await rowAction(page, "plugins", "Compress");
  const compress = page.getByRole("dialog", { name: "Compress plugins" });
  await compress.getByLabel("Format").selectOption("tar.xz");
  await page.keyboard.press("Enter");
  await compress.getByRole("button", { name: "Compress" }).press("Enter");
  await expect(compress.getByRole("alert")).toHaveText(
    "This node cannot create tar.xz archives yet. Choose tar.gz or zip.",
  );
  await expect(compress.getByLabel("Format")).toBeFocused();
  await check(page, "compress-refused");
  await page.keyboard.press("Escape");

  await rowAction(page, "backup.zip", "Extract");
  const extract = page.getByRole("dialog", { name: "Extract backup.zip" });
  await extract.getByRole("radio", { name: "An existing folder" }).check();
  await extract.getByRole("button", { name: "Extract" }).press("Enter");
  await expect(extract.getByRole("alert")).toHaveText(
    "This node cannot extract into an existing folder yet. Choose a new folder.",
  );
  await check(page, "extract-refused");
  await page.keyboard.press("Escape");
  await expect(page.getByRole("region", { name: "File operations" })).toHaveCount(0);

  const pull = await openPull(page);
  await page.keyboard.type("http://example.com/plugin.jar");
  await expect(pull.getByText(/This address is not encrypted/)).toBeVisible();
  await page.keyboard.press("Enter");
  await expect(pull.getByRole("alert")).toContainText("It has to allow plain http");
  await check(page, "pull-http");
});

// Task: TASK-0588 AC-04
// AC: SPEC-0003 AC-56
test("a newer node: tar.xz, a merge and plain http work", async ({ page }) => {
  await openFiles(page, "next");
  const operations = page.getByRole("region", { name: "File operations" });
  await rowAction(page, "plugins", "Compress");
  await page.getByLabel("Format").selectOption("tar.xz");
  await page.getByRole("button", { name: "Compress" }).press("Enter");
  await expect(operations.getByText("Compress: Done")).toBeVisible({ timeout: 10_000 });
  await expect(page.getByRole("link", { name: "plugins.tar.xz" })).toBeVisible();
  await pressButton(page, "Dismiss");

  await rowAction(page, "maps.7z", "Extract");
  const extract = page.getByRole("dialog", { name: "Extract maps.7z" });
  await expect(extract.getByText(/Not every node can extract \.7z files yet/)).toBeVisible();
  await extract.getByRole("radio", { name: "An existing folder" }).check();
  await extract.getByLabel("Target folder").fill("missing");
  await page.keyboard.press("Enter");
  await expect(extract.getByRole("alert")).toHaveText(
    "The file or folder does not exist (any more).",
  );
  await extract.getByLabel("Target folder").fill("plugins");
  await check(page, "extract-merge");
  await extract.getByRole("button", { name: "Extract" }).press("Enter");
  await expect(operations.getByText("maps.7z")).toBeVisible();
  await expect(operations.getByText("Extract: Done")).toBeVisible({ timeout: 15_000 });
  await expect(operations).toContainText("skipped because a folder or link is in the way: 2");
  await check(page, "operations-merge", operations);
  await pressButton(page, "Dismiss");

  const pull = await openPull(page);
  await page.keyboard.type("http://example.com/plugin.jar");
  await page.keyboard.press("Enter");
  await expect(pull).toBeHidden();
  await expect(operations.getByText("Download from URL: Done")).toBeVisible({ timeout: 15_000 });
});

test.describe("German", () => {
  test.use({ locale: "de-DE" });

  // Task: TASK-0588 AC-04
  test("the long texts fit at 320 CSS px", async ({ page }) => {
    await openFiles(page, "today");
    await page.getByRole("button", { name: "Aktionen für backup.zip" }).press("Enter");
    await clickMenuItem(page, "Entpacken");
    await page.getByRole("radio", { name: "Einen vorhandenen Ordner" }).check();
    await page.getByRole("button", { name: "Entpacken" }).press("Enter");
    await expect(page.getByRole("alert")).toContainText("Wählen Sie einen neuen Ordner.");
    await check(page, "extract-refused-de");
    await openEditor(page, "server.properties", "today");
    await expect(page.getByLabel("Sprache")).toHaveValue("auto");
    await check(page, "editor-de");
  });

  // Task: TASK-0771 AC-02, AC-04
  // AC: SPEC-0003 AC-56
  // AC: SPEC-0014 AC-15
  test("formats, a merge and a partial delete address the reader as Sie", async ({ page }) => {
    const seen: string[] = [];
    const look = async (name: string, view: Locator) => {
      await check(page, name, view);
      seen.push((await view.textContent()) ?? "");
    };
    const act = async (entry: string, item: string) => {
      await page.getByRole("button", { name: `Aktionen für ${entry}` }).press("Enter");
      await clickMenuItem(page, item);
    };
    const dialog = page.getByRole("dialog");
    const operations = page.getByRole("region", { name: "Dateivorgänge" });
    await openFiles(page, "next");

    await act("plugins", "Komprimieren");
    await dialog.getByLabel("Format").selectOption("tar.bz2");
    await look("compress-de", dialog);
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();

    await act("maps.7z", "Entpacken");
    await expect(dialog.getByLabel("Name des neuen Ordners")).toHaveValue("maps");
    await look("extract-new-de", dialog);
    await dialog.getByRole("radio", { name: "Einen vorhandenen Ordner" }).check();
    await dialog.getByLabel("Zielordner").fill("plugins");
    await look("extract-merge-de", dialog);
    await dialog.getByRole("button", { name: "Entpacken" }).press("Enter");
    await expect(operations).toContainText(
      "übersprungen, weil ein Ordner oder Link im Weg ist: 2",
      { timeout: 15_000 },
    );
    await look("operations-merge-de", operations);

    await act("modpack", "Löschen");
    await pressButton(page, "Eintrag löschen");
    const kept = page.getByRole("alert").filter({ hasText: "Nicht alles wurde gelöscht" });
    await expect(
      kept.getByRole("region", { name: "Gebliebene Dateien" }).getByRole("listitem"),
    ).toHaveText(["modpack/license.key", "modpack/config/server.lock"]);
    await look("partial-delete-de", kept);
    expect(seen.join(" ")).not.toMatch(/\b(du|dein|deine|deinen|dich|dir)\b/i);
  });
});
