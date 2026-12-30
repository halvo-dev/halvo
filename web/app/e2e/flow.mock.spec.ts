import { expect, test } from "@playwright/test";
import {
  followLink,
  openNavGroup,
  pressButton,
  recordCspViolations,
  signInWithKeyboard,
  unexpectedCspViolations,
} from "./helpers";

// The whole M1 browser flow, keyboard only, against the MSW-backed preview.
test("log in → node → enrollment → server → start → console → stop → log out", async ({ page }) => {
  const cspViolations = await recordCspViolations(page);
  await page.goto("/login?mock=fresh");
  await signInWithKeyboard(page);
  await expect(page.getByRole("heading", { level: 1, name: "Servers" })).toBeVisible();

  // Node and enrollment.
  await openNavGroup(page, "Infrastructure");
  await followLink(page, "Nodes");
  await expect(page.getByRole("heading", { level: 1, name: "Nodes" })).toBeFocused();
  // TASK-0280: the form opens in a dialog from the header's primary button.
  const add = page.getByRole("button", { name: "Add a node" }).first();
  await add.focus();
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByLabel("Name")).toBeFocused();
  await page.keyboard.type("node-1");
  await page.keyboard.press("Tab");
  await page.keyboard.type("https://node-1.example.com:8443");
  await page.keyboard.press("Enter");
  await expect(dialog.getByRole("heading", { name: "Enroll node-1" })).toBeFocused();
  await expect(dialog.getByTestId("enrollment-command")).toContainText("halvod enroll --panel");
  await expect(dialog.getByText("Connected", { exact: true })).toBeVisible({ timeout: 10_000 });
  await dialog.getByRole("button", { name: "Done" }).focus();
  await page.keyboard.press("Enter");
  await expect(page.getByTestId("enrollment-command")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Add a node" })).toBeFocused();

  // Server from the test egg.
  await followLink(page, "Servers");
  await followLink(page, "Create server");
  await expect(page.getByRole("heading", { level: 1, name: "Create server" })).toBeFocused();
  await page.getByLabel("Name", { exact: true }).focus();
  await page.keyboard.type("Lobby");
  await page.getByLabel("Node", { exact: true }).focus();
  await page.getByLabel("Node", { exact: true }).selectOption({ label: "node-1" });
  await pressButton(page, "Create server");
  await expect(page.getByRole("heading", { level: 1, name: "Lobby" })).toBeFocused();
  await expect(page.getByRole("button", { name: "Start", exact: true })).toBeEnabled({
    timeout: 10_000,
  });

  // Start: the console shows the ready line.
  await pressButton(page, "Start");
  // TASK-0433 (AC-04): once the sent command succeeded, the power group's one
  // status line names the state the server reached.
  await expect(page.getByRole("status").filter({ hasText: "The server is running." })).toBeVisible({
    timeout: 15_000,
  });
  const terminal = page.getByRole("region", { name: "Console output" });
  await expect(terminal).toContainText("Halvo test server ready", { timeout: 10_000 });
  // The console head names the connection, the pill in the header the state.
  const connection = page.locator("[data-console-header] [data-connection]");
  const processState = page.locator("[data-process-state]");
  await expect(connection).toHaveText("Connected");
  await expect(processState).toHaveText("Running");

  // A command and its echo; ↑ brings it back.
  const input = page.getByLabel("Console command");
  await input.focus();
  await page.keyboard.type("hello");
  await page.keyboard.press("Enter");
  await expect(terminal).toContainText("echo: hello");
  await expect(input).toHaveValue("");
  await page.keyboard.press("ArrowUp");
  await expect(input).toHaveValue("hello");
  await page.keyboard.press("ArrowDown");
  await expect(input).toHaveValue("");

  // Stop.
  await pressButton(page, "Stop");
  await expect(page.getByRole("status").filter({ hasText: "The server is stopped." })).toBeVisible({
    timeout: 15_000,
  });
  await expect(connection).toHaveText("Connected");
  await expect(processState).toHaveText("Offline");

  // Log out: /servers then needs a new login.
  await page.getByRole("button", { name: "User menu" }).focus();
  await page.keyboard.press("Enter");
  await page.getByRole("menuitem", { name: "Sign out" }).focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { level: 1, name: "Sign in to Halvo" })).toBeVisible();
  await page.goto("/servers");
  await expect(page).toHaveURL(/\/login\?next=%2Fservers/);

  // Only xterm.js's own runtime <style> elements may be blocked (see helpers.ts).
  expect(unexpectedCspViolations(await cspViolations())).toEqual([]);
});
