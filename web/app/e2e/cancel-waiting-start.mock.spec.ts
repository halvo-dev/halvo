// TASK-0643: a server that crashed and that its node decided to restart offers
// Stop while it is offline, on its page and in the row menu of the server list
// (mock scenario `crash-restart`): by keyboard, with the focus kept, with the
// German text at 320 CSS px, axe in both colour schemes, no CSP violation.
// TASK-0653: where the node reports its waiting start (`crash-waiting`,
// `host-restart`), the page also says why the server starts again.
import { expect, type Page, test } from "@playwright/test";
import {
  expectNoAxeViolations,
  expectNoAxeViolationsWithOpenMenu,
  expectNoHorizontalScroll,
  waitForAnimations,
} from "./axe";
import { recordCspViolations, unexpectedCspViolations } from "./helpers";

const SERVER = "/servers/srv_01jd0000000000000000000001?mock=crash-restart";
const LIST = "/servers?mock=crash-restart";

const note = (page: Page) => page.locator('[data-power-note="automatic-restart"]');

// Task: TASK-0643 AC-01
// Task: TASK-0643 AC-02
test("the server page offers Stop beside Start and keeps the focus", async ({ page }) => {
  const violations = await recordCspViolations(page);
  await page.goto(SERVER);
  const stop = page.getByRole("button", { name: "Stop", exact: true });
  await expect(stop).toBeEnabled();
  await expect(note(page)).toHaveText("Stop cancels an automatic restart that is still waiting.");
  await expect(note(page)).toBeVisible();
  await stop.focus();
  await page.keyboard.press("Enter");
  await expect(page.getByText("The server is stopped.")).toBeVisible();
  await expect(stop).toHaveCount(0);
  await expect(note(page)).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Start", exact: true })).toBeFocused();
  expect(unexpectedCspViolations(await violations())).toEqual([]);
});

// Task: TASK-0653 AC-02
for (const [scenario, text] of [
  ["crash-waiting", /^The server crashed and starts again at .+\. Stop cancels this start\.$/],
  [
    "host-restart",
    "The node was restarted. The server starts again by itself. Stop cancels this start.",
  ],
] as const) {
  test(`the server page names the reason of a waiting start (${scenario})`, async ({ page }) => {
    await page.goto(`${SERVER.split("?")[0]}?mock=${scenario}`);
    const stop = page.getByRole("button", { name: "Stop", exact: true });
    await expect(note(page)).toHaveText(text);
    await expect(note(page)).toBeVisible();
    await stop.focus();
    await page.keyboard.press("Enter");
    await expect(page.getByText("The server is stopped.")).toBeVisible();
    await expect(note(page)).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Start", exact: true })).toBeFocused();
  });
}

// Task: TASK-0643 AC-02
test("the row menu of the server list offers Stop by keyboard", async ({ page }) => {
  await page.goto(LIST);
  const trigger = page.getByRole("button", { name: "More actions for Lobby" });
  await trigger.focus();
  await page.keyboard.press("Enter");
  const stop = page.getByRole("menuitem", { name: "Stop", exact: true });
  await expect(stop).toBeVisible();
  await expect(page.getByRole("menuitem", { name: "Start", exact: true })).toBeVisible();
  await waitForAnimations(page);
  await expectNoAxeViolationsWithOpenMenu(page);
  for (let step = 0; step < 6; step += 1) {
    if (await stop.evaluate((item) => item === document.activeElement)) break;
    await page.keyboard.press("ArrowDown");
  }
  await expect(stop).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page.getByText("Stopped.")).toBeVisible({ timeout: 15_000 });
  await expect(trigger).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("menuitem", { name: "Start", exact: true })).toBeVisible();
  await expect(stop).toHaveCount(0);
});

// Task: TASK-0660 AC-02
for (const colorScheme of ["light", "dark"] as const) {
  test(`the palette asks with the server page's words (${colorScheme})`, async ({ page }) => {
    await page.emulateMedia({ colorScheme });
    await page.goto(SERVER);
    await expect(note(page)).toBeVisible();
    await page.keyboard.press("Control+k");
    const palette = page.getByRole("dialog", { name: "Jump to" });
    await palette.getByRole("combobox").fill("lobby stop");
    await palette.getByRole("option", { name: /^Stop Lobby/ }).click();
    const confirm = page.getByRole("alertdialog", { name: "Stop Lobby?" });
    await expect(confirm).toHaveAccessibleDescription(
      "Stop cancels an automatic restart that is still waiting.",
    );
    await waitForAnimations(page);
    await expectNoAxeViolations(page);
    await confirm.getByRole("button", { name: "Stop" }).focus();
    await page.keyboard.press("Enter");
    // Nothing waits any more: the page takes its note and its Stop button away.
    await expect(note(page)).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Stop", exact: true })).toHaveCount(0);
  });
}

test.describe("German at 320 px", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  for (const colorScheme of ["light", "dark"] as const) {
    // Task: TASK-0643 AC-02
    test(`the note wraps, axe (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await page.goto(SERVER);
      await expect(page.getByRole("button", { name: "Stoppen", exact: true })).toBeVisible();
      await expect(note(page)).toHaveText(
        "„Stoppen“ bricht einen noch ausstehenden automatischen Neustart ab.",
      );
      // Nothing of the sentence is cut off.
      expect(
        await note(page).evaluate(
          (line) => line.scrollWidth <= line.clientWidth && line.scrollHeight <= line.clientHeight,
        ),
      ).toBe(true);
      await expectNoHorizontalScroll(page);
      await waitForAnimations(page);
      await expectNoAxeViolations(page);
    });

    // Task: TASK-0653 AC-02
    test(`the reason wraps, axe (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await page.goto(SERVER.replace("crash-restart", "crash-waiting"));
      await expect(note(page)).toHaveText(
        /^Der Server ist abgestürzt und startet am .+ wieder\. „Stoppen“ bricht diesen Start ab\.$/,
      );
      expect(
        await note(page).evaluate(
          (line) => line.scrollWidth <= line.clientWidth && line.scrollHeight <= line.clientHeight,
        ),
      ).toBe(true);
      await expectNoHorizontalScroll(page);
      await waitForAnimations(page);
      await expectNoAxeViolations(page);
    });
  }
});
