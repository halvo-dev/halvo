import { expect, type Page, test } from "@playwright/test";
import { recordCspViolations, unexpectedCspViolations } from "./helpers";

const SERVER = "/servers/srv_01jd0000000000000000000001?mock=servers";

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

function cell(page: Page, text: string) {
  return page.locator(".halvo-terminal .xterm-rows span").filter({ hasText: text }).first();
}

test("the accessibility tree exposes the console output (screenReaderMode)", async ({ page }) => {
  const output = await openConsole(page);
  const rows = output.getByRole("list").getByRole("listitem");
  await expect(rows.filter({ hasText: "Halvo test server ready" })).toHaveCount(1);
  await send(page, "hello");
  await expect(rows.filter({ hasText: "echo: hello" })).toHaveCount(1);
});

test("ANSI colours and text attributes render under the strict CSP", async ({ page }) => {
  const violations = await recordCspViolations(page);
  await openConsole(page);
  await send(page, "colors");
  await expect(cell(page, "inverse text")).toBeVisible();

  // ESC[31m → palette red (xterm-fg-1).
  await expect(cell(page, "red text")).toHaveCSS("color", "rgb(204, 80, 88)");
  // ESC[38;5;33m → palette class, ESC[38;2;255;0;0m → nearest palette class (196).
  await expect(cell(page, "palette blue")).toHaveCSS("color", "rgb(0, 135, 255)");
  await expect(cell(page, "truecolor red")).toHaveCSS("color", "rgb(255, 0, 0)");
  // Drawn with the palette class, not with an inline colour the CSP would block.
  await expect(cell(page, "truecolor red")).toHaveClass(/\bxterm-fg-196\b/);
  await expect(cell(page, "bold text")).toHaveCSS("font-weight", "700");
  await expect(cell(page, "italic text")).toHaveCSS("font-style", "italic");
  await expect(cell(page, "underlined text")).toHaveCSS("text-decoration-line", "underline");
  await expect(cell(page, "inverse text")).toHaveCSS("color", "rgb(7, 11, 14)");
  await expect(cell(page, "inverse text")).toHaveCSS("background-color", "rgb(216, 226, 231)");

  const recorded = await violations();
  expect(recorded.length).toBeGreaterThan(0);
  expect(unexpectedCspViolations(recorded)).toEqual([]);
});
