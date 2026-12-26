// TASK-0586: the console extras in a real browser against the mock panel:
// copy all and download (AC-01), the history across a reload (AC-02), links
// (AC-03, negative case 1), carriage returns (AC-04) and the password prompt
// (negative case 2), all under the strict CSP and without axe violations.
import { readFile } from "node:fs/promises";
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations } from "./axe";
import { recordCspViolations, unexpectedCspViolations } from "./helpers";

const SERVER = "/servers/srv_01jd0000000000000000000001?mock=servers";
const SAMPLE = "/servers/srv_01jd0000000000000000000001?mock=console-sample";
const DOCS_URL = "https://docs.example.org/console";

async function openConsole(page: Page) {
  await page.goto(SERVER);
  const output = page.getByRole("region", { name: "Console output" });
  await expect(output).toContainText("Halvo test server ready");
  return output;
}

async function send(page: Page, line: string) {
  await page.getByLabel("Console command").fill(line);
  await page.keyboard.press("Enter");
}

// xterm replaces its row elements whenever it redraws, so an element found a
// moment ago can already be gone. Its place on the screen stays the same:
// find and measure it in one step (evaluateAll), then point there, as a
// person does. This also reaches xterm's screen layer, which takes the
// pointer above the rows.
async function pointAt(page: Page, text: string) {
  const cells = page.locator(".halvo-terminal .xterm-rows span").filter({ hasText: text });
  let point = { x: 0, y: 0 };
  await expect(async () => {
    const box = await cells.evaluateAll((found) => {
      const { x, y, width, height } = found[0]?.getBoundingClientRect() ?? new DOMRect();
      return { x, y, width, height };
    });
    expect(box.width).toBeGreaterThan(0);
    point = { x: box.x + box.width / 2, y: box.y + box.height / 2 };
  }).toPass({ timeout: 5000 });
  await page.mouse.move(point.x, point.y);
  return point;
}

async function clickAt(page: Page, text: string) {
  const { x, y } = await pointAt(page, text);
  await page.mouse.click(x, y);
}

test("AC-01: copy all and download give the console output as plain text with a timestamped name", async ({
  page,
  context,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const output = await openConsole(page);
  await send(page, "colors");
  await expect(output).toContainText("inverse text");

  await page.getByRole("button", { name: "Copy all" }).click();
  await expect(page.getByText("Copied", { exact: true })).toBeVisible();
  const copied = await page.evaluate(() => navigator.clipboard.readText());
  expect(copied).toBe(
    [
      "Halvo test server ready",
      "red text",
      "truecolor red",
      "palette blue",
      "bold text italic text underlined text",
      "inverse text",
      "",
    ].join("\n"),
  );
  expect(copied).not.toContain("\u001b");

  const [download] = await Promise.all([
    page.waitForEvent("download"),
    page.getByRole("button", { name: "Download" }).click(),
  ]);
  expect(download.suggestedFilename()).toMatch(/-console-\d{4}-\d{2}-\d{2}-\d{6}\.log$/);
  const path = await download.path();
  expect(await readFile(path, "utf8")).toBe(copied);
});

test.describe("390x844 phone", () => {
  test.use({ viewport: { width: 390, height: 844 } });

  // AC-01 on a phone: the toolbar row has no room left (TASK-0433 AC-06), so
  // "Copy all" and "Download" sit in one menu at the end of the command row.
  test("AC-01: copy all and download from the command row's menu", async ({ page, context }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    const output = await openConsole(page);
    await send(page, "colors");
    await expect(output).toContainText("inverse text");

    const toolbar = page.getByRole("toolbar", { name: "Console view" });
    await expect(toolbar.getByRole("button", { name: "Copy all" })).toBeHidden();
    await expect(toolbar.getByRole("button", { name: "Download" })).toBeHidden();

    const more = page.getByRole("button", { name: "More console actions" });
    // Scanned closed: Base UI's open menu adds focus guards that axe flags in every menu.
    await expectNoAxeViolations(page);
    await more.click();
    await expect(page.getByRole("menuitem", { name: "Download" })).toBeVisible();
    // TASK-0630: while the menu's opening animation runs, Playwright retries
    // the click and scrolls the page before a retried click. The menu hangs
    // in the sticky header and follows its button a moment later; if that is
    // between mouse down and up, the click is lost. So menu items are clicked
    // without scrolling, here and wherever the page can scroll under a menu.
    await page.getByRole("menuitem", { name: "Copy all" }).click({ scroll: "none" });
    await expect(page.getByText("Copied", { exact: true })).toBeVisible();
    await expect(more).toBeFocused();
    const copied = await page.evaluate(() => navigator.clipboard.readText());
    expect(copied).toBe(
      [
        "Halvo test server ready",
        "red text",
        "truecolor red",
        "palette blue",
        "bold text italic text underlined text",
        "inverse text",
        "",
      ].join("\n"),
    );

    // Keyboard: Enter opens, the arrows move, Escape closes and returns the focus.
    await page.keyboard.press("Enter");
    await expect(page.getByRole("menuitem", { name: "Copy all" })).toBeFocused();
    await page.keyboard.press("ArrowDown");
    await expect(page.getByRole("menuitem", { name: "Download" })).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("menu")).toHaveCount(0);
    await expect(more).toBeFocused();

    await more.click();
    const [download] = await Promise.all([
      page.waitForEvent("download"),
      page.getByRole("menuitem", { name: "Download" }).click({ scroll: "none" }),
    ]);
    expect(download.suggestedFilename()).toMatch(/-console-\d{4}-\d{2}-\d{2}-\d{6}\.log$/);
    expect(await readFile(await download.path(), "utf8")).toBe(copied);
  });
});

test("AC-02: the command history survives a reload", async ({ page }) => {
  await openConsole(page);
  await send(page, "say first");
  await send(page, "say second");
  await expect(page.getByRole("region", { name: "Console output" })).toContainText(
    "echo: say second",
  );
  await page.reload();
  await expect(page.getByRole("region", { name: "Console output" })).toContainText(
    "Halvo test server ready",
  );
  const input = page.getByRole("textbox", { name: "Console command" });
  await input.focus();
  await page.keyboard.press("ArrowUp");
  await expect(input).toHaveValue("say second");
  await page.keyboard.press("ArrowUp");
  await expect(input).toHaveValue("say first");
});

test("AC-03: an http(s) address opens in a new tab without opener and referrer; other schemes stay text", async ({
  page,
  context,
}) => {
  const violations = await recordCspViolations(page);
  await context.route("https://docs.example.org/**", (route) =>
    route.fulfill({ contentType: "text/html", body: "<title>Docs</title><p>docs</p>" }),
  );
  const output = await openConsole(page);
  await send(page, "links");
  await expect(output).toContainText("data:text/html,hi");

  // Negative case 1: hovering javascript: or data: text shows no link, and a click opens nothing.
  const opened: string[] = [];
  context.on("page", (other) => opened.push(other.url()));
  const hostile = "javascript:alert(document.domain)";
  await pointAt(page, hostile);
  await expect(page.locator(".halvo-terminal .xterm-screen")).not.toHaveClass(
    /xterm-cursor-pointer/,
  );
  await clickAt(page, hostile);
  await clickAt(page, "data:text/html,hi");

  await pointAt(page, DOCS_URL);
  await expect(page.locator(".halvo-terminal .xterm-screen")).toHaveClass(/xterm-cursor-pointer/);
  const [docs] = await Promise.all([context.waitForEvent("page"), clickAt(page, DOCS_URL)]);
  await docs.waitForLoadState();
  expect(docs.url()).toBe(DOCS_URL);
  // rel="noopener noreferrer": no way back to the console page, no referrer.
  expect(await docs.evaluate(() => window.opener === null)).toBe(true);
  expect(await docs.evaluate(() => document.referrer)).toBe("");
  expect(opened).toEqual([DOCS_URL]);

  expect(unexpectedCspViolations(await violations())).toEqual([]);
});

test("AC-04: a carriage-return progress bar overwrites its line instead of stacking", async ({
  page,
}) => {
  const output = await openConsole(page);
  await send(page, "progress");
  await expect(output).toContainText("Done preparing level");
  const rows = output.getByRole("list").getByRole("listitem");
  await expect(rows.filter({ hasText: "Preparing spawn area" })).toHaveCount(1);
  await expect(rows.filter({ hasText: "Preparing spawn area: 100%" })).toHaveCount(1);
  await expect(output).not.toContainText("57%");
});

test("negative 2: an entry at a password prompt is masked, never stored, and the state passes axe", async ({
  page,
}) => {
  await openConsole(page);
  await send(page, "login");
  const field = page.getByLabel("Console command");
  await expect(field).toHaveAttribute("type", "password");
  await expect(page.getByText("The server asks for a password.", { exact: false })).toBeVisible();
  await expectNoAxeViolations(page);

  await field.fill("hunter2");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("region", { name: "Console output" })).toContainText(
    "Logged in as admin",
  );
  await expect(page.getByRole("textbox", { name: "Console command" })).toHaveAttribute(
    "type",
    "text",
  );
  const stored = await page.evaluate(() => JSON.stringify({ ...window.localStorage }));
  expect(stored).toContain("login");
  expect(stored).not.toContain("hunter2");
});

// Alpenglow, rule 5: the reading position holds while lines arrive, and the
// command field keeps the focus through the view controls.
test("a paused console holds its place and the command field keeps the focus", async ({ page }) => {
  await openConsole(page);
  for (let round = 0; round < 3; round += 1) await send(page, "flood");
  const field = page.getByRole("textbox", { name: "Console command" });
  const follow = page.getByRole("button", { name: "Follow" });
  await follow.click();
  await expect(follow).toHaveAttribute("aria-pressed", "false");
  await expect(field).toBeFocused();
  const firstRow = () =>
    page.locator(".halvo-terminal .xterm-rows > div").evaluateAll((rows) =>
      rows
        .slice(0, 5)
        .map((row) => row.textContent)
        .join("|"),
    );
  const before = await firstRow();
  // Every flood adds a "held back" message under the output, which gets shorter.
  for (const held of ["20", "40", "60"]) {
    await send(page, "flood");
    await expect(page.getByRole("button", { name: `${held} new lines` })).toBeVisible();
    await expect.poll(firstRow).toBe(before);
  }
  await page.getByRole("button", { name: "Errors" }).click();
  await expect(field).toBeFocused();
  await page.getByRole("button", { name: "All", exact: true }).click();
  await expect(field).toBeFocused();
});

// xterm measures its cells in the page, so an inherited letter spacing made
// every row wider than the terminal and cut the last characters of a wrapped line.
for (const width of [390, 1440]) {
  test(`a wrapped line keeps its last characters (${width} px)`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await openConsole(page);
    await send(page, "W".repeat(400));
    const rows = page.locator(".halvo-terminal .xterm-rows > div").filter({ hasText: /^W+$/ });
    await expect(rows.first()).toBeVisible();
    const overflow = await rows.first().evaluate((row) => {
      const text = document.createRange();
      text.selectNodeContents(row);
      return text.getBoundingClientRect().right - row.getBoundingClientRect().right;
    });
    expect(overflow).toBeLessThan(1);
  });
}

// The `console-sample` scenario (design comparisons) and the empty filter result.
test.describe("the sample log", () => {
  for (const viewport of [
    { width: 1440, height: 900 },
    { width: 390, height: 844 },
  ]) {
    test(`filters to its warnings and errors, or says that none match (${viewport.width} px)`, async ({
      page,
    }) => {
      await page.setViewportSize(viewport);
      await page.goto(SAMPLE);
      const output = page.getByRole("region", { name: "Console output" });
      await expect(output).toContainText("Saved the game");
      const note = page.locator("[data-console-empty-filter]");
      await expect(note).toBeEmpty();
      await page.getByRole("button", { name: "Errors", exact: true }).click();
      await expect(output).toContainText("Shop 'spawn-3' has no owner");
      await expect(output).not.toContainText("Saved the game");
      await expect(note).toBeEmpty();

      // The default scenario has no error: the text stands inside the output.
      await page.goto(SERVER);
      await expect(output).toContainText("Halvo test server ready");
      const input = page.getByLabel("Console command");
      await input.focus();
      await page.getByRole("button", { name: "Errors", exact: true }).click();
      await expect(note).toHaveText("No errors in the loaded output.");
      await expect(note).toBeInViewport({ ratio: 1 });
      await expect(input).toBeFocused();
      const back = page.getByRole("button", { name: "Show all lines" });
      const [area, text, button] = await Promise.all([
        output.boundingBox(),
        note.boundingBox(),
        back.boundingBox(),
      ]);
      if (area === null || text === null || button === null) throw new Error("not laid out");
      expect(text.y).toBeGreaterThanOrEqual(area.y);
      expect(button.y + button.height).toBeLessThanOrEqual(area.y + area.height);
      expect(button.height).toBeGreaterThanOrEqual(24);
      await expectNoAxeViolations(page);
      await back.click();
      await expect(output).toContainText("Halvo test server ready");
      await expect(note).toBeEmpty();
    });
  }
});
