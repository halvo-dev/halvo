// TASK-0433 (design critique 2026-12-05): the server overview with the console
// as its focal point (Alpenglow: under the header and the usage tiles, the
// history behind a disclosure, SFTP in the header's menu), the console toolbar (find,
// level filter, follow with "N new lines"), the crash summary (mock console
// command `crash`), the power status line, a short keyboard path to the
// command field, axe in both colour schemes, the mobile order and the phone
// layout (header, tiles, then a console that is tall enough to read).
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { recordCspViolations, unexpectedCspViolations } from "./helpers";

const OVERVIEW = "/servers/srv_01jd0000000000000000000001?mock=servers";

async function openOverview(page: Page) {
  await page.goto(OVERVIEW);
  await expect(page.getByRole("heading", { level: 2, name: "Console" })).toBeVisible();
  await expect(page.getByText("Halvo test server ready").first()).toBeAttached();
}

async function send(page: Page, command: string) {
  const field = page.getByRole("textbox", { name: "Console command" });
  await field.fill(command);
  await field.press("Enter");
}

/**
 * The find mark covers the rendered `text` in the output: its box overlaps
 * the first character of the newest occurrence (within one text node) by at
 * least half.
 */
async function expectMarked(page: Page, text: string) {
  const mark = page.locator("[data-find-match]");
  await expect(mark).toBeVisible();
  await expect
    .poll(() =>
      page.evaluate((needle) => {
        const markBox = document.querySelector("[data-find-match]")?.getBoundingClientRect();
        const rows = document.querySelector(".xterm-rows");
        if (markBox === undefined || rows === null) return "missing";
        const walker = document.createTreeWalker(rows, NodeFilter.SHOW_TEXT);
        let hit: DOMRect | undefined;
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          const at = node.textContent?.indexOf(needle) ?? -1;
          if (at < 0) continue;
          const range = document.createRange();
          range.setStart(node, at);
          range.setEnd(node, at + 1);
          hit = range.getBoundingClientRect();
        }
        if (hit === undefined) return "no text";
        const overlapX = Math.min(markBox.right, hit.right) - Math.max(markBox.left, hit.left);
        const overlapY = Math.min(markBox.bottom, hit.bottom) - Math.max(markBox.top, hit.top);
        return overlapX >= hit.width / 2 && overlapY >= hit.height / 2 ? "marked" : "off";
      }, text),
    )
    .toBe("marked");
}

type SeededExit = { reason: string; exit_code: number | null };
type DetailGate = { hold: boolean; release?: () => void; seed: SeededExit | null };

/**
 * TASK-0485: wraps fetch before the app loads. While `seed` is set, each
 * server resource read reports that exit as the last one, stamped when the
 * response arrives (so it is fresh); while `hold` is set, the read waits for
 * `release`, so the console's frames arrive before the page's server data.
 */
async function gateServerDetail(page: Page, seed: SeededExit | null) {
  await page.addInitScript((initial: SeededExit | null) => {
    const original = window.fetch.bind(window);
    const gate: DetailGate = { hold: false, seed: initial };
    (window as unknown as { __detailGate: DetailGate }).__detailGate = gate;
    window.fetch = async (...args: Parameters<typeof fetch>) => {
      const response = await original(...args);
      const request = args[0];
      const url = request instanceof Request ? request.url : String(request);
      const method = request instanceof Request ? request.method : (args[1]?.method ?? "GET");
      if (method !== "GET" || !response.ok || !/\/api\/client\/servers\/srv_[^/?]+$/.test(url)) {
        return response;
      }
      if (gate.hold) {
        await new Promise<void>((resolve) => {
          gate.release = resolve;
        });
      }
      if (gate.seed === null) return response;
      const body = (await response.json()) as Record<string, unknown>;
      body.last_exit = { ...gate.seed, occurred_at: new Date().toISOString() };
      return new Response(JSON.stringify(body), {
        status: response.status,
        statusText: response.statusText,
        headers: response.headers,
      });
    };
  }, seed);
}

async function setDetailGate(page: Page, change: { hold?: boolean; seed?: SeededExit }) {
  await page.evaluate((next) => {
    const gate = (window as unknown as { __detailGate: DetailGate }).__detailGate;
    if (next.seed !== undefined) gate.seed = next.seed;
    if (next.hold !== undefined) {
      gate.hold = next.hold;
      if (!next.hold) gate.release?.();
    }
  }, change);
}

/** The text of the terminal's screen-reader rows (what the output shows). */
function outputRows(page: Page) {
  return page.getByRole("region", { name: "Console output" }).getByRole("listitem");
}

test.describe("1440x900", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  // Task: TASK-0433 AC-01
  test("the console is the focal point and the rest is calm", async ({ page }) => {
    await openOverview(page);
    const state = page.getByRole("region", { name: "State and controls" });
    await expect(state).toBeVisible();
    await state.getByRole("button", { name: "More server actions" }).click();
    await expect(page.getByRole("menuitem", { name: "Connection (SFTP)" })).toHaveAttribute(
      "href",
      /\/servers\/srv_01jd0000000000000000000001\/settings$/,
    );
    await page.keyboard.press("Escape");
    await expect(page.getByRole("menu")).toHaveCount(0);
    await expect(page.getByRole("region", { name: "Connect" })).toHaveCount(0);
    // The history and its chips wait behind one disclosure.
    await expect(page.getByRole("group", { name: "Time range" })).toHaveCount(0);
    await page.getByText("History (24 h)").click();
    await expect(page.getByRole("group", { name: "Time range" })).toBeVisible();
    await page.getByText("History (24 h)").click();
    await expect(page.locator("[data-diagnostics]")).not.toHaveAttribute("open", "");

    const ratio = await page.evaluate(
      () => document.documentElement.scrollHeight / window.innerHeight,
    );
    expect(ratio).toBeLessThanOrEqual(1.1);
    const areas = await page.evaluate(() => {
      const area = (element: Element | null) => {
        const box = element?.getBoundingClientRect();
        return box === undefined ? 0 : box.width * box.height;
      };
      const rail = Array.from(document.querySelectorAll("section, details")).filter(
        // What a closed disclosure holds still has a box; only what shows counts.
        (element) => element.closest("[data-console-box]") === null && element.checkVisibility(),
      );
      return {
        console: area(document.querySelector("[data-console-box]")),
        largestOther: Math.max(
          ...rail
            .filter((element) => element.querySelector("[data-console-box]") === null)
            .map(area),
        ),
      };
    });
    expect(areas.console).toBeGreaterThan(areas.largestOther * 2);
  });

  // Task: TASK-0433 AC-02
  test("find, level filter and follow work on the output", async ({ page }) => {
    const violations = await recordCspViolations(page);
    await openOverview(page);
    await send(page, "flood");
    await expect(outputRows(page).filter({ hasText: "line 20" })).toHaveCount(1);

    // Ctrl+F inside the console focuses the find field; the count is the live text.
    await page.getByRole("textbox", { name: "Console command" }).focus();
    await page.keyboard.press("Control+f");
    const find = page.getByRole("searchbox", { name: "Find in the console output" });
    await expect(find).toBeFocused();
    await find.fill("line 1");
    const count = page.locator("[data-find-count]");
    await expect(count).toHaveAttribute("aria-live", "polite");
    // "line 1" and "line 10" … "line 19".
    await expect(count).toHaveText("11 of 11");
    await find.press("Enter");
    await expect(count).toHaveText("1 of 11");
    // The current match is drawn over the output (not as an xterm selection, which the CSP blocks).
    await expect(page.locator("[data-find-match]")).toBeVisible();
    await find.press("Shift+Enter");
    await expect(count).toHaveText("11 of 11");
    await find.fill("no such text");
    await expect(count).toHaveText("No matches");
    await find.press("Escape");
    await expect(find).toHaveValue("");

    // Follow off: new lines are held and counted; the button returns to the end.
    const follow = page.getByRole("button", { name: "Follow" });
    await expect(follow).toHaveAttribute("aria-pressed", "true");
    await follow.click();
    await expect(follow).toHaveAttribute("aria-pressed", "false");
    await send(page, "flood");
    const more = page.getByRole("button", { name: "20 new lines" });
    await expect(more).toBeVisible();
    await more.click();
    await expect(more).toHaveCount(0);
    await expect(follow).toHaveAttribute("aria-pressed", "true");

    // Level filter: client-side over the kept lines.
    await send(page, "crash");
    await expect(outputRows(page).filter({ hasText: "[12:00:02 ERROR]" })).toHaveCount(1);
    await page.getByRole("button", { name: "Errors" }).click();
    await expect(outputRows(page).filter({ hasText: "line 20" })).toHaveCount(0);
    await expect(outputRows(page).filter({ hasText: "[12:00:01 WARN]" })).toHaveCount(0);
    await expect(outputRows(page).filter({ hasText: "[12:00:02 ERROR]" })).toHaveCount(1);
    await page.getByRole("button", { name: "Warnings" }).click();
    await expect(outputRows(page).filter({ hasText: "[12:00:01 WARN]" })).toHaveCount(1);
    await page.getByRole("button", { name: "All", exact: true }).click();
    await expect(outputRows(page).filter({ hasText: "line 20" }).first()).toBeAttached();

    // The view controls are one toolbar: one tab stop, arrow keys inside.
    const toolbar = page.getByRole("toolbar", { name: "Console view" });
    await toolbar.getByRole("button", { name: "All", exact: true }).focus();
    await page.keyboard.press("ArrowRight");
    await expect(toolbar.getByRole("button", { name: "Warnings" })).toBeFocused();
    await page.keyboard.press("End");
    // TASK-0586: "Copy all" and "Download" follow "Follow" while there is output.
    await expect(toolbar.getByRole("button", { name: "Download" })).toBeFocused();
    // "Copy selection" appears only while output is selected.
    await expect(toolbar.getByRole("button", { name: "Copy selection" })).toHaveCount(0);
    expect(unexpectedCspViolations(await violations())).toEqual([]);
  });

  // Task: TASK-0433 AC-03
  test("an unexpected stop shows the crash summary", async ({ page }) => {
    await openOverview(page);
    await send(page, "crash");
    const summary = page.locator("[data-crash-summary]");
    await expect(summary).toContainText("The server stopped unexpectedly");
    await expect(summary.locator("[data-crash-facts]")).toContainText("exit code 1");
    // TASK-0485: the crash card carries the last-exit hook the real-stack tests read.
    await expect(summary.locator("[data-crash-facts][data-last-exit]")).toHaveCount(1);
    await expect(summary.locator("[data-crash-line]")).toHaveText(
      "[12:00:02 ERROR]: Encountered an unexpected exception java.lang.IllegalStateException",
    );
    // The command row's start call is replaced, not repeated.
    await expect(page.getByRole("button", { name: "Start the server" })).toHaveCount(0);
    await summary.getByRole("button", { name: "Show in log" }).click();
    await expect(summary.getByRole("button", { name: "Restart" })).toBeVisible();
    // Reduced motion needs no variant: nothing animates.
    await waitForAnimations(page);
    await summary.getByRole("button", { name: "Restart" }).click();
    await expect(summary).toHaveCount(0, { timeout: 15_000 });
  });

  // Task: TASK-0433 AC-03
  test("a crash right after a completed restart still shows the summary (review B1)", async ({
    page,
  }) => {
    await openOverview(page);
    const state = page.getByRole("region", { name: "State and controls" });
    await state.getByRole("button", { name: "Restart" }).click();
    await expect(state.getByText("The server was restarted.")).toBeVisible({ timeout: 15_000 });
    await expect(page.getByRole("textbox", { name: "Console command" })).toBeEnabled();
    await send(page, "crash");
    await expect(page.locator("[data-crash-summary]")).toBeVisible();
  });

  // Task: TASK-0433 AC-03
  test("a deliberate kill is no crash, even before the server resource answers (review B2)", async ({
    page,
  }) => {
    await openOverview(page);
    // Hold the server resource so the daemon's offline frame arrives first.
    await page.evaluate(() => {
      const original = window.fetch.bind(window);
      const holder = window as unknown as { __release?: () => void; __hold?: boolean };
      holder.__hold = true;
      window.fetch = async (...args: Parameters<typeof fetch>) => {
        const response = await original(...args);
        const url =
          typeof args[0] === "string" ? args[0] : String((args[0] as Request).url ?? args[0]);
        if (holder.__hold === true && /\/api\/client\/servers\/srv_[^/]+$/.test(url)) {
          await new Promise<void>((resolve) => {
            holder.__release = resolve;
          });
        }
        return response;
      };
    });
    await page.getByRole("button", { name: "More server actions" }).click();
    await page.getByRole("menuitem", { name: "Kill", exact: true }).click();
    await page.getByRole("button", { name: "Kill now", exact: true }).click();
    // The confirmation is still closing (it hides the page from the accessibility tree).
    await expect(
      page.getByRole("textbox", { name: "Console command", includeHidden: true }),
    ).toBeDisabled({ timeout: 15_000 });
    await expect(page.locator("[data-crash-summary]")).toHaveCount(0);
    await page.evaluate(() => {
      const holder = window as unknown as { __release?: () => void; __hold?: boolean };
      holder.__hold = false;
      holder.__release?.();
    });
    await expect(page.getByRole("dialog")).toHaveCount(0);
    await expect(page.locator("[data-crash-summary]")).toHaveCount(0);
  });

  // Task: TASK-0485 (review: strict mode)
  test("the last exit shows once while the server resource still says running", async ({
    page,
  }) => {
    await gateServerDetail(page, { reason: "out_of_memory", exit_code: 137 });
    await openOverview(page);
    const exits = page.locator("[data-last-exit]");
    // Running: the last exit is the quiet line above the console.
    await expect(exits).toHaveCount(1);
    await expect(page.locator("[data-crash-summary]")).toHaveCount(0);
    // The daemon's offline frame arrives; the server resource still says running.
    await setDetailGate(page, { hold: true });
    await send(page, "crash");
    const summary = page.locator("[data-crash-summary]");
    await expect(summary).toBeVisible();
    await expect(summary.locator('[data-crash-facts][data-last-exit="out_of_memory"]')).toHaveCount(
      1,
    );
    await expect(exits).toHaveCount(1);
    // What the real-stack harness reads (test/e2e/harness/ui.ts lastExit): one element.
    await expect(page.locator('[data-last-exit="out_of_memory"]')).toBeVisible();
    // Once the server resource says offline, the card still carries it alone.
    await setDetailGate(page, { hold: false });
    const state = page.getByRole("region", { name: "State and controls" });
    await expect(state.locator('[data-state="offline"]').first()).toBeVisible();
    await expect(summary).toBeVisible();
    await expect(exits).toHaveCount(1);
  });

  // Task: TASK-0485 (review: honest hook)
  test("the crash card names a reason other than out of memory, also without exit code", async ({
    page,
  }) => {
    await gateServerDetail(page, null);
    await openOverview(page);
    await setDetailGate(page, { seed: { reason: "disk_quota_exceeded", exit_code: null } });
    await send(page, "crash");
    const facts = page.locator("[data-crash-summary] [data-crash-facts]");
    await expect(facts).toHaveAttribute("data-last-exit", "disk_quota_exceeded");
    await expect(facts).toContainText("Last exit: Stopped: disk limit exceeded (");
    await expect(facts).not.toContainText("exit code");
    await expect(page.locator("[data-last-exit]")).toHaveCount(1);
  });

  for (const from of ["a level filter", "paused output"] as const) {
    // Task: TASK-0433 AC-03
    test(`"Show in log" marks the error line from ${from} (review B3)`, async ({ page }) => {
      await openOverview(page);
      if (from === "a level filter") {
        await page.getByRole("button", { name: "Warnings" }).click();
      } else {
        await page.getByRole("button", { name: "Follow" }).click();
      }
      await send(page, "crash");
      const summary = page.locator("[data-crash-summary]");
      await summary.getByRole("button", { name: "Show in log" }).click();
      await expect(page.getByRole("button", { name: "All", exact: true })).toHaveAttribute(
        "aria-pressed",
        "true",
      );
      await expectMarked(page, "[12:00:02 ERROR]");
    });
  }

  // Task: TASK-0433 AC-02
  test("the find mark follows filters and sits on wide characters (review should-fix 1, 2)", async ({
    page,
  }) => {
    await openOverview(page);
    await send(page, "漢漢 ABC");
    const find = page.getByRole("searchbox", { name: "Find in the console output" });
    await find.fill("ABC");
    await expectMarked(page, "ABC");
    await send(page, "crash");
    await find.fill("ERROR");
    await expectMarked(page, "ERROR");
    // After filtering, the same match sits on another row: the mark moves with it.
    await page.getByRole("button", { name: "Errors" }).click();
    await expectMarked(page, "ERROR");
    await find.fill("ABC");
    await expect(page.locator("[data-find-count]")).toHaveText("No matches");
    await expect(page.locator("[data-find-match]")).toBeHidden();
  });

  // Task: TASK-0433 AC-02
  for (const width of [1180, 1280, 1440, 1530]) {
    test(`selecting, copying and pausing never resize the output at ${width} px`, async ({
      page,
      context,
    }) => {
      await context.grantPermissions(["clipboard-read", "clipboard-write"]);
      await page.setViewportSize({ width, height: 900 });
      await openOverview(page);
      const output = page.getByRole("region", { name: "Console output" });
      const height = async () => Math.round((await output.boundingBox())?.height ?? 0);
      const before = await height();
      const screen = await page.locator(".xterm-screen").boundingBox();
      expect(screen).not.toBeNull();
      if (screen === null) return;
      await page.mouse.move(screen.x + 2, screen.y + 8);
      await page.mouse.down();
      await page.mouse.move(screen.x + 120, screen.y + 8, { steps: 5 });
      await page.mouse.up();
      const copy = page.getByRole("button", { name: "Copy selection" });
      await expect(copy).toBeVisible();
      expect(await height()).toBe(before);
      await copy.click();
      await expect(page.getByRole("status").filter({ hasText: "Copied" })).toBeVisible();
      expect(await page.evaluate(() => navigator.clipboard.readText())).toContain("Halvo");
      await expect(copy).toBeVisible();
      await page.getByRole("button", { name: "Copy all" }).click();
      await expect(page.getByRole("status").filter({ hasText: "Copied" })).toHaveCount(2);
      await page.getByRole("button", { name: "Follow" }).click();
      expect(await height()).toBe(before);
    });
  }

  // Task: TASK-0433 AC-02
  test("copying a selection works; the only CSP report is xterm's known one (review should-fix 5)", async ({
    page,
    context,
  }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    const violations = await recordCspViolations(page);
    await openOverview(page);
    const screen = await page.locator(".xterm-screen").boundingBox();
    expect(screen).not.toBeNull();
    if (screen === null) return;
    await page.mouse.move(screen.x + 2, screen.y + 8);
    await page.mouse.down();
    await page.mouse.move(screen.x + 120, screen.y + 8, { steps: 5 });
    await page.mouse.up();
    const copy = page.getByRole("button", { name: "Copy selection" });
    await copy.click();
    await expect(page.getByRole("status").filter({ hasText: "Copied" })).toBeVisible();
    expect(await page.evaluate(() => navigator.clipboard.readText())).toContain("Halvo");
    // Pre-existing (integration/m5 too, web/app/README.md "Console"): xterm
    // writes the selection colour into each selected cell as a style
    // attribute, which the CSP blocks. Exactly that sample is accepted here;
    // nothing else may appear.
    const xtermSelection = (violation: { directive: string; sample: string }) =>
      violation.directive === "style-src-attr" &&
      /^background-color:#[0-9a-f]{6};$/.test(violation.sample);
    expect(
      unexpectedCspViolations(await violations()).filter((violation) => !xtermSelection(violation)),
    ).toEqual([]);
  });

  // Task: TASK-0433 AC-04
  test("power actions confirm in one status line", async ({ page }) => {
    await openOverview(page);
    const state = page.getByRole("region", { name: "State and controls" });
    await state.getByRole("button", { name: "Stop" }).click();
    await expect(
      state.getByRole("status").filter({ hasText: /Stop command sent|stopped/ }),
    ).toBeVisible();
    await expect(
      state.getByRole("status").filter({ hasText: "The server is stopped." }),
    ).toBeVisible({ timeout: 15_000 });
  });

  // Task: TASK-0433 AC-05
  test("Tab reaches the command field in under 10 stops after the tab row", async ({ page }) => {
    await openOverview(page);
    const helper = page.locator(".xterm-helper-textarea");
    await expect(helper).toHaveAttribute("tabindex", "-1");
    await expect(page.getByRole("region", { name: "Console output" })).toBeAttached();
    // From the end of the tab row (coordinator, msg_59c84bb3d2ef). Since TASK-0435
    // the row ends with its "More" menu trigger after the Settings tab (TASK-0441).
    await page
      .getByRole("navigation", { name: "Server sections" })
      .getByRole("button", { name: "More" })
      .focus();
    const output = page.getByRole("region", { name: "Console output" });
    let stops = 0;
    let outputReached = false;
    for (; stops < 30; stops += 1) {
      await page.keyboard.press("Tab");
      const isCommand = await page
        .getByRole("textbox", { name: "Console command" })
        .evaluate((field) => field === document.activeElement);
      if (isCommand) break;
      outputReached = await output.evaluate((region) => region === document.activeElement);
    }
    // TASK-0480 (SPEC-0001 AC-47, WCAG 2.1.1): the output region is a stop
    // of its own, right before the command field, so the budget is 10 (was < 10).
    expect(stops + 1).toBeLessThanOrEqual(10);
    expect(outputReached).toBe(true);
    await page.keyboard.press("Shift+Tab");
    await expect(output).toBeFocused();
    await expect(output).toHaveCSS("outline-style", "solid");
  });

  for (const colorScheme of ["dark", "light"] as const) {
    // TASK-0480 (WCAG 2.4.7): the focused output region shows its focus.
    test(`the output region shows a visible focus outline in ${colorScheme}`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await openOverview(page);
      const output = page.getByRole("region", { name: "Console output" });
      await page.getByRole("textbox", { name: "Console command" }).focus();
      await page.keyboard.press("Shift+Tab");
      await expect(output).toBeFocused();
      await expect(output).toHaveCSS("outline-style", "solid");
      await expect(output).toHaveCSS("outline-width", "2px");
    });
  }

  for (const colorScheme of ["dark", "light"] as const) {
    // Task: TASK-0433 AC-02
    test(`axe ${colorScheme} with the toolbar and the crash summary`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await openOverview(page);
      await send(page, "crash");
      await expect(page.locator("[data-crash-summary]")).toBeVisible();
      await page.getByRole("searchbox", { name: "Find in the console output" }).fill("ERROR");
      await expectNoAxeViolations(page);
    });
  }
});

test.describe("390x844 phone", () => {
  test.use({ viewport: { width: 390, height: 844 } });

  // Task: TASK-0433 AC-06
  test("the console is announced on the first view and takes over half the screen", async ({
    page,
  }) => {
    await openOverview(page);
    // State and power stand above everything else.
    const state = page.getByRole("region", { name: "State and controls" });
    await expect(state.getByRole("button", { name: "Stop" })).toBeVisible();
    await expect(state.getByRole("button", { name: "Restart" })).toBeVisible();
    // Alpenglow: the tiles come first, so the console starts on the first view
    // and gets more than half the screen once it is scrolled to.
    const view = await page.evaluate(() => {
      const box = document.querySelector("[data-console-box]")?.getBoundingClientRect();
      const output = document
        .querySelector('section[aria-label="Console output"]')
        ?.getBoundingClientRect();
      return {
        top: (box?.top ?? Number.POSITIVE_INFINITY) / window.innerHeight,
        box: (box?.height ?? 0) / window.innerHeight,
        output: (output?.height ?? 0) / window.innerHeight,
      };
    });
    expect(view.top).toBeLessThan(0.75);
    expect(view.box).toBeGreaterThanOrEqual(0.55);
    expect(view.output).toBeGreaterThanOrEqual(0.3);
    // The resize edge stays.
    await expect(page.getByRole("separator", { name: "Console height" })).toBeVisible();
    // The find field waits behind its toggle; Escape closes it and returns the focus.
    const toggle = page.locator("[data-console-find-toggle]");
    const find = page.getByRole("searchbox", { name: "Find in the console output" });
    await expect(find).toBeHidden();
    await toggle.click();
    await expect(find).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(find).toBeHidden();
    await expect(toggle).toBeFocused();
    // Ctrl+F opens it too.
    await page.getByRole("textbox", { name: "Console command" }).focus();
    await page.keyboard.press("Control+f");
    await expect(find).toBeFocused();
  });
});

for (const viewport of [
  { width: 390, height: 844 },
  { width: 320, height: 700 },
]) {
  test.describe(`${viewport.width}x${viewport.height}`, () => {
    test.use({ viewport });

    // Task: TASK-0433 AC-06
    test("state and power first, then usage, then the console, then the diagnostics", async ({
      page,
    }) => {
      await openOverview(page);
      const top = async (selector: string) =>
        page
          .locator(selector)
          .first()
          .evaluate((element) => element.getBoundingClientRect().top);
      const state = await page
        .getByRole("region", { name: "State and controls" })
        .evaluate((element) => element.getBoundingClientRect().top);
      const consoleTop = await top("[data-console-box]");
      const usage = await top("[data-live-charts]");
      expect(state).toBeLessThan(usage);
      expect(usage).toBeLessThan(consoleTop);
      expect(consoleTop).toBeLessThan(await top("[data-diagnostics]"));
      await expectNoHorizontalScroll(page);
    });

    for (const colorScheme of ["dark", "light"] as const) {
      // Task: TASK-0433 AC-06
      test(`axe ${colorScheme}`, async ({ page }) => {
        await page.emulateMedia({ colorScheme });
        await openOverview(page);
        await expectNoAxeViolations(page);
      });
    }
  });
}
