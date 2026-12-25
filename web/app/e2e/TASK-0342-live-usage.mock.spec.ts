// TASK-0342 AC-05..AC-07, AC-09: the live usage block (meter list plus one
// history chart, behind the "History (24 h)" disclosure since TASK-0433) and the same meter on the server cards. axe in both colour
// schemes at 1280 and 390 px for the near-limit, unlimited, offline and
// history-error states; reflow at 320 CSS px in German (Sie); the chips and
// the chart with the keyboard only; no CSP violation from the SVG marks.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { recordCspViolations, unexpectedCspViolations } from "./helpers";

const LOBBY = "/servers/srv_01jd0000000000000000000001";

async function open(page: Page, scenario: string) {
  await page.goto(`${LOBBY}?mock=${scenario}`);
  await expect(page.locator("[data-live-charts]")).toBeVisible();
  await expect(page.locator('[data-usage-value="memory"]')).not.toContainText("—");
}

/**
 * TASK-0433: the history sits behind the "History (24 h)" disclosure and
 * loads when first opened. `keyboard` opens it with Enter on its summary.
 */
async function openHistory(page: Page, keyboard?: "keyboard") {
  const summary = page.locator("[data-usage-history-disclosure] > summary");
  if (keyboard === undefined) {
    await summary.click();
  } else {
    await summary.focus();
    await page.keyboard.press("Enter");
  }
  await expect(page.locator("[data-usage-history-disclosure]")).toHaveAttribute("open", "");
}

const STATES = [
  { scenario: "usage-near", ready: "[data-usage-history]" },
  { scenario: "usage-unlimited", ready: "[data-usage-history]" },
  { scenario: "usage-offline", ready: "[data-history-gaps]" },
  { scenario: "usage-history-error", ready: "[data-load-error]" },
] as const;

for (const width of [1280, 390] as const) {
  test.describe(`${width} px`, () => {
    test.use({ viewport: { width, height: 900 } });
    for (const colorScheme of ["dark", "light"] as const) {
      for (const state of STATES) {
        test(`axe: ${state.scenario} (${colorScheme})`, async ({ page }) => {
          await page.emulateMedia({ colorScheme });
          await open(page, state.scenario);
          await openHistory(page);
          await expect(page.locator(state.ready).first()).toBeVisible();
          await expectNoAxeViolations(page);
          await expectNoHorizontalScroll(page);
        });
      }
    }
  });
}

test.describe("near the limit", () => {
  test.use({ viewport: { width: 1280, height: 900 } });

  test("warns in colour, icon and words; values and bars sit flush", async ({ page }) => {
    const violations = await recordCspViolations(page);
    await open(page, "usage-near");
    const block = page.locator("[data-live-charts]");
    for (const id of ["memory", "disk"]) {
      const meter = block.locator(`[data-usage="${id}"]`);
      await expect(meter).toContainText("at the limit");
      await expect(meter.locator("[data-meter]")).toHaveAttribute("data-level", "full");
    }
    await expect(block.locator('[data-usage="cpu"] [data-meter]')).toHaveAttribute(
      "data-level",
      "near",
    );
    // Assistive technology reads each bar as a meter with the same words.
    const memoryMeter = block.getByRole("meter", { name: "Memory" });
    await expect(memoryMeter).toHaveAttribute("max", "100");
    await expect(memoryMeter).toHaveAttribute("aria-valuetext", /GiB \/ 8 GiB, at the limit/);
    await expect(block.getByRole("meter", { name: "CPU" })).toHaveAttribute(
      "aria-valuetext",
      /\/ 400%, near the limit/,
    );
    // One tile per reading: value / limit on one line, flush with its bar.
    const lefts = await block
      .locator("[data-usage]:has([data-meter])")
      .evaluateAll((tiles) =>
        tiles.map((tile) =>
          ["[data-usage-value]", "[data-meter]"].map((part) =>
            Math.round(tile.querySelector(part)?.getBoundingClientRect().left ?? -1),
          ),
        ),
      );
    expect(lefts).toHaveLength(3);
    for (const [value, bar] of lefts) expect(value).toBe(bar);
    const heights = await block
      .locator("[data-usage-value]")
      .evaluateAll((cells) => cells.map((cell) => Math.round(cell.getBoundingClientRect().height)));
    expect(Math.max(...heights)).toBeLessThanOrEqual(24);
    // The history is scaled to the limit.
    await openHistory(page);
    await expect(block.locator("[data-usage-history] figcaption")).toContainText("Limit 400%");
    expect(unexpectedCspViolations(await violations())).toEqual([]);
  });

  test("the switches and the chart work with the keyboard only", async ({ page }) => {
    await open(page, "usage-near");
    await openHistory(page, "keyboard");
    const history = page.locator("[data-usage-history-block]");
    const memory = history.getByRole("button", { name: "Memory" });
    await memory.focus();
    await page.keyboard.press("Enter");
    await expect(memory).toHaveAttribute("aria-pressed", "true");
    const range = history.getByRole("button", { name: "6 h" });
    await range.focus();
    await page.keyboard.press("Space");
    await expect(range).toHaveAttribute("aria-pressed", "true");
    const plot = history.getByRole("img", { name: "Memory, last 6 hours" });
    await plot.focus();
    await expect(plot).toBeFocused();
    const readout = history.locator("[data-history-readout]");
    await expect(readout).toContainText("now");
    await page.keyboard.press("Home");
    await expect(history.locator("[data-history-cursor]")).toBeAttached();
    await expect(readout).not.toContainText("now");
    await page.keyboard.press("Escape");
    await expect(readout).toContainText("now");
  });
});

test.describe("unlimited and offline", () => {
  test.use({ viewport: { width: 1280, height: 900 } });

  test("without limits the meters say so and draw no scale", async ({ page }) => {
    await open(page, "usage-unlimited");
    for (const id of ["cpu", "memory", "disk"]) {
      const meter = page.locator(`[data-usage="${id}"]`);
      await expect(meter).toContainText("no limit");
      await expect(meter.locator("[data-meter]")).toHaveCount(0);
      await expect(meter.getByRole("meter")).toHaveCount(0);
    }
  });

  test("the offline node dims the values and the history marks the missing minutes", async ({
    page,
  }) => {
    await open(page, "usage-offline");
    await expect(page.locator("[data-meters-note]")).toContainText("not connected");
    await openHistory(page);
    await expect(page.locator("[data-history-gaps]")).toContainText("no samples for");
    await expect(page.locator("[data-history-gap]").first()).toBeAttached();
  });
});

test.describe("German at 320 CSS px", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  test("reflows without horizontal scroll", async ({ page }) => {
    await page.goto(`${LOBBY}?mock=usage-near`);
    await expect(page.locator("[data-live-charts]")).toContainText("Aktuelle Auslastung");
    await openHistory(page);
    await expect(page.locator("[data-usage-history-block]")).toContainText("Verlauf");
    await expectNoHorizontalScroll(page);
  });
});

test.describe("server cards use the same meter", () => {
  test.use({ viewport: { width: 1280, height: 900 } });

  // TASK-0432: the server list is one table; the row's memory cell carries the meter.
  test("rows in the server list show value / limit with the shared bar", async ({ page }) => {
    await page.goto("/servers?mock=usage-near");
    const card = page.locator("[data-server-row]").filter({
      has: page.getByRole("link", { name: "Lobby", exact: true }),
    });
    await expect(card.locator('td [data-usage="memory"]')).toContainText("/ 8 GiB");
    await expect(card.locator('td [data-usage="memory"] [data-meter]')).toHaveAttribute(
      "data-level",
      "full",
    );
    await expectNoAxeViolations(page);
  });
});
