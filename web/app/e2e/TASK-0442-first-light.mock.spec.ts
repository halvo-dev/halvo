import { expect, type Locator, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";

// TASK-0442 "Erstes Licht" (wow mockup 03 Erstes Licht, 2026-12-05 design archive):
// when this viewer's start brings a server up, the row's state mark settles
// in and one alpenglow hairline runs along the row's top edge in 600 ms,
// once; under reduced motion the row only says "Running since just now".
// The mock (`servers-many`) has Survival offline; a start runs through
// "starting" to "running" within a few seconds.

test.use({ trace: "off", video: "off" });

// Determinism (TASK-0442 review): `Date` is fixed for every test, so no
// time window can close while a slow machine works through the mock: the
// start note (60 s, power-intent.ts) and the list's follow-up (60 s) both
// compare Date.now(). Timers and animations still run in real time. Every
// wait is on a state (a row's state, an animation's `finished` promise),
// never on a duration.
const FIXED_NOW = new Date("2026-11-23T10:00:00Z");
/** The mock moves a start one step per server read; a busy machine reads slowly. */
const STATE_TIMEOUT = 45_000;

test.beforeEach(async ({ page }) => {
  test.setTimeout(120_000);
  await page.clock.setFixedTime(FIXED_NOW);
});

/**
 * Before axe: the pointer leaves the page and finite one-shot animations
 * (the beam, the fade, a mark settling in) jump to their end state, so axe
 * measures the settled colours without racing a frame callback.
 */
async function settle(page: Page) {
  await page.mouse.move(0, 0);
  await page.evaluate(() => {
    for (const animation of document.getAnimations()) {
      const timing = animation.effect?.getComputedTiming();
      if (timing !== undefined && timing.iterations !== Number.POSITIVE_INFINITY) {
        animation.finish();
      }
    }
  });
}

const SURVIVAL = '[data-server-row="srv_01jd0000000000000000000002"]';

async function open(page: Page, width: number) {
  await page.setViewportSize({ width, height: width < 600 ? 844 : 1000 });
  await page.goto("/servers?mock=servers-many");
  // The first load builds the lazy route chunks; a busy machine needs longer.
  await expect(page.getByRole("region", { name: "Summary" })).toBeVisible({
    timeout: STATE_TIMEOUT,
  });
  return page.locator(SURVIVAL);
}

/** Start Survival from its quick actions (fine pointer) by keyboard. */
async function startByKeyboard(page: Page, row: Locator) {
  const actions = row.getByRole("group", { name: /^Actions for Survival/ });
  await actions.getByRole("link", { name: "Console" }).focus();
  await page.keyboard.press("Tab");
  const start = actions.getByRole("button", { name: "Start" });
  await expect(start).toBeFocused();
  await page.keyboard.press("Enter");
  // The focus stays on the toggle while the command is followed.
  await expect(actions.locator("[data-power]")).toBeFocused();
}

/** Start Survival from its row menu (the phone way). */
async function startFromMenu(page: Page, row: Locator) {
  await row.getByRole("button", { name: /^More actions for Survival/ }).click();
  await page.getByRole("menuitem", { name: "Start" }).click({ scroll: "none" });
}

/** The first-light animations on the page: name, timing and animated properties. */
async function beams(page: Page) {
  return page.evaluate(() =>
    document
      .getAnimations()
      .filter((animation) => (animation as CSSAnimation).animationName === "first-light")
      .map((animation) => {
        const effect = animation.effect as KeyframeEffect;
        const timing = effect.getComputedTiming();
        const properties = new Set(
          effect
            .getKeyframes()
            .flatMap((frame) =>
              Object.keys(frame).filter(
                (key) => !["offset", "computedOffset", "easing", "composite"].includes(key),
              ),
            ),
        );
        return {
          duration: timing.duration,
          iterations: timing.iterations,
          properties: [...properties].sort(),
        };
      }),
  );
}

// Task: TASK-0442 AC-01
test("first load stays still: no line, no fresh words", async ({ page }) => {
  const row = await open(page, 1440);
  await expect(row).toBeVisible();
  await expect(page.locator("[data-first-light]")).toHaveCount(0);
  await expect(page.locator("[data-first-light-fresh]")).toHaveCount(0);
  expect(await beams(page)).toEqual([]);
});

for (const width of [1440, 390]) {
  // Task: TASK-0442 AC-03
  // The palette trigger (TASK-0443) is named by its own text, so a scan with
  // the palette closed passes WCAG 2.5.3 (label in name) at every width; this
  // failed every page's axe scan from md up on integration/m6.
  test(`the closed palette trigger is named by its text at ${width} px`, async ({ page }) => {
    await open(page, width);
    const trigger = page.locator("[data-palette-trigger]");
    await expect(trigger).toHaveAccessibleName("Jump to …");
    await expect(trigger).not.toHaveAttribute("aria-label");
    await expect(trigger).toHaveAttribute("aria-keyshortcuts", "Control+K Meta+K");
    await settle(page);
    await expectNoAxeViolations(page);
  });
}

for (const scheme of ["dark", "light"] as const) {
  // Task: TASK-0442 AC-01
  // Task: TASK-0442 AC-03
  test(`the viewer's start lights the row once (${scheme}, 1440 px, keyboard)`, async ({
    page,
  }) => {
    await page.emulateMedia({ colorScheme: scheme, reducedMotion: "no-preference" });
    const row = await open(page, 1440);
    await startByKeyboard(page, row);
    const line = row.locator("[data-first-light]");
    await expect(line).toHaveCount(1, { timeout: STATE_TIMEOUT });
    // One 600 ms run of transform and opacity, never a loop.
    const running = await beams(page);
    expect(running).toHaveLength(1);
    expect(running[0]).toEqual({
      duration: 600,
      iterations: 1,
      properties: ["opacity", "transform"],
    });
    // On the row's top edge, the full row width, taking no space.
    const [rowBox, lineBox] = await Promise.all([row.boundingBox(), line.boundingBox()]);
    expect(Math.abs((lineBox?.y ?? 0) - ((rowBox?.y ?? 0) - 1))).toBeLessThanOrEqual(1);
    expect(Math.abs((lineBox?.width ?? 0) - (rowBox?.width ?? 0))).toBeLessThanOrEqual(1);
    expect(lineBox?.height).toBe(2);
    await expect(row.locator('[data-slot="state-mark"]').first()).toHaveAttribute(
      "data-changed",
      "",
    );
    await expect(row.getByText("Running since just now")).toBeVisible();
    // AC-03: the status line is the one announcement, read but not shown twice.
    const status = row.locator("[data-power-status]");
    await expect(status).toHaveAttribute("role", "status");
    await expect(status).toHaveText("Running now.");
    await expect(row.locator('[role="status"]:not(:empty), [aria-live]:not(:empty)')).toHaveCount(
      1,
    );
    // The line ends invisible and does not run again on later refreshes.
    await line.evaluate((node) =>
      Promise.all(
        (node.firstElementChild as Element).getAnimations().map((animation) => animation.finished),
      ),
    );
    expect(
      await line.evaluate((node) => getComputedStyle(node.firstElementChild as Element).opacity),
    ).toBe("0");
    await settle(page);
    await expectNoAxeViolations(page);
  });
}

// Task: TASK-0442 AC-02
test("reduced motion: no line, the words stay for a minute", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark", reducedMotion: "reduce" });
  const row = await open(page, 1440);
  await startByKeyboard(page, row);
  const fresh = row.locator("[data-first-light-fresh]");
  await expect(fresh).toHaveText("Running since just now", { timeout: STATE_TIMEOUT });
  await expect(row.locator("[data-first-light]")).toBeHidden();
  expect(await beams(page)).toEqual([]);
  // Static: no fade either.
  expect(await fresh.evaluate((node) => node.getAnimations().length)).toBe(0);
  expect(await fresh.evaluate((node) => getComputedStyle(node).opacity)).toBe("1");
  await settle(page);
  await expectNoAxeViolations(page);
});

for (const width of [390, 320]) {
  // Task: TASK-0442 AC-01
  // Task: TASK-0442 AC-02
  test(`the stacked phone row lights the same way at ${width} px`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: "light", reducedMotion: "no-preference" });
    const row = await open(page, width);
    await startFromMenu(page, row);
    await expect(row.locator("[data-first-light]")).toHaveCount(1, { timeout: STATE_TIMEOUT });
    await expect(row.getByText("Running since just now")).toBeVisible();
    await expectNoHorizontalScroll(page);
    await settle(page);
    await expectNoAxeViolations(page);
  });
}

// Task: TASK-0442 AC-04
test("the SFTP tip leads to the server's settings and facts are spaced", async ({ page }) => {
  await page.setViewportSize({ width: 1600, height: 1000 });
  await page.goto("/servers?mock=servers");
  const tip = page.getByRole("region", { name: "Tip" });
  await expect(tip).toContainText("Settings under About this server");
  await tip.getByRole("link", { name: "Open the SFTP connection" }).click();
  await expect(page).toHaveURL(/\/servers\/srv_[0-9a-z]+\/settings$/);
  await expect(page.getByRole("region", { name: "About this server" })).toBeVisible({
    timeout: STATE_TIMEOUT,
  });

  await page.setViewportSize({ width: 900, height: 1000 });
  await page.goto("/servers?mock=servers");
  const meta = page.locator("[data-row-meta]").first();
  await expect(meta).toHaveText(/^\S+ · \S+/);
  await page.evaluate(() => document.fonts.ready);
  // Every " · " on the page (rows, advisories) keeps the dot's own advance: once
  // guarded for Overpass, the check now guards the same for Inter.
  const dotWidths = () =>
    page.evaluate(() => {
      const widths: number[] = [];
      const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const text = node.textContent ?? "";
        for (let index = text.indexOf("·"); index !== -1; index = text.indexOf("·", index + 1)) {
          const range = document.createRange();
          range.setStart(node, index);
          range.setEnd(node, index + 1);
          const box = range.getBoundingClientRect();
          if (box.height > 0) widths.push(box.width);
        }
      }
      return widths;
    });
  // The rows come one after the other, and the first one may have two dots only.
  await expect.poll(async () => (await dotWidths()).length).toBeGreaterThan(2);
  const dots = await dotWidths();
  expect(dots.length).toBeGreaterThan(2);
  for (const width of dots) expect(width).toBeGreaterThan(2);
});

for (const motion of ["no-preference", "reduce"] as const) {
  // Task: TASK-0442 AC-01
  // Task: TASK-0442 AC-02
  // Task: TASK-0442 AC-03
  test(`the console head marks the viewer's start the same way (${motion})`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: "dark", reducedMotion: motion });
    await page.setViewportSize({ width: 1440, height: 1000 });
    await page.goto("/servers/srv_01jd0000000000000000000002?mock=servers-many");
    const head = page.locator("[data-console-header]");
    await expect(head.getByRole("heading", { name: "Console" })).toBeVisible({
      timeout: STATE_TIMEOUT,
    });
    await expect(head.getByRole("status")).toHaveText("Connected", { timeout: STATE_TIMEOUT });
    // Alpenglow: the page's header names the process state, once and announced.
    const badges = page.locator("[data-header-badges]");
    await expect(badges.locator("[data-process-state][aria-live=polite]")).toHaveText("Offline");
    await expect(head.locator("[data-first-light]")).toHaveCount(0);
    await page
      .getByRole("region", { name: "State and controls" })
      .getByRole("button", { name: "Start", exact: true })
      .click();
    const fresh = head.locator("[data-first-light-fresh]");
    await expect(fresh).toHaveText("Connected", { timeout: STATE_TIMEOUT });
    // The head's status line keeps its words; the header's pill is the one announcement.
    await expect(head.getByRole("status")).toHaveText("Connected");
    await expect(badges.locator("[data-process-state][aria-live=polite]")).toHaveText("Running", {
      timeout: STATE_TIMEOUT,
    });
    if (motion === "reduce") {
      await expect(head.locator("[data-first-light]")).toBeHidden();
      expect(await beams(page)).toEqual([]);
    } else {
      await expect(head.locator("[data-first-light]")).toHaveCount(1);
    }
    await settle(page);
    await expectNoAxeViolations(page);
  });
}
