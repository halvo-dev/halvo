// TASK-0279: the eggs page as grouped lists (AC-01), the egg index
// suggestions while there are few eggs (AC-02), the summary strip (AC-03)
// and AC-Q: keyboard, 320 px reflow, axe in both themes and the screenshot
// matrix (1, 3 and 12 eggs; 1440 and 390 px; dark and light).
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { expectNoTruncation } from "./layout";

const MANY = "/admin/eggs?mock=eggs-many";
const FEW = "/admin/eggs?mock=servers";
const ONE = "/admin/eggs?mock=empty";
const INDEX_DOWN = "/admin/eggs?mock=eggs-index-down";

/** Every row has its variable count (each row reads its egg). */
async function rowsSettled(page: Page, count: number): Promise<void> {
  await expect(page.locator("[data-egg]")).toHaveCount(count);
  await expect(page.locator("[data-variables]")).toHaveCount(count);
}

test.describe("eggs page", () => {
  // Task: TASK-0279 AC-01, AC-03
  test("twelve eggs grouped by category, with the summary strip", async ({ page }) => {
    await page.goto(MANY);
    await rowsSettled(page, 12);
    const groups = page.locator("[data-category]");
    // Categories with at least two eggs, then the single ones in one list.
    expect(
      await groups.evaluateAll((all) => all.map((g) => g.getAttribute("data-category"))),
    ).toEqual(["proxy", "minecraft", "steam", "single"]);
    await expect(page.locator('[data-category="minecraft"] [data-egg]')).toHaveCount(4);
    // Each row: servers, variables, images, source and last change.
    const paper = page.locator('[data-egg="egg_01jd0000000000000000000101"]');
    await expect(paper.locator("[data-fact=servers]")).toHaveText("4 servers");
    await expect(paper.locator("[data-variables]")).toHaveText("5 variables");
    await expect(paper.locator("[data-fact=images]")).toHaveText("3 images");
    await expect(paper.locator("[data-source]")).toHaveAttribute("data-source", "PTDL_v2");
    await expect(paper.locator("time")).toHaveAttribute("datetime", "2026-11-11T09:30:00Z");
    await expect(paper.locator("time")).toBeVisible();
    const summary = page.locator('[data-summary="eggs"]');
    await expect(summary.locator("[data-fact=eggs] dd")).toHaveText("12");
    await expect(summary.locator("[data-fact=servers] dd")).toHaveText("11");
    await expect(summary.locator("[data-fact=unused] dd")).toHaveText("5");
    await expect(summary.locator("[data-fact=imported] dd")).toHaveText("10 / 2");
    await expect(summary.locator("[data-fact=latest] a")).toHaveText("MariaDB");
    // Twelve eggs are not few: no suggestions.
    await expect(page.locator("[data-suggestions]")).toHaveCount(0);
  });

  // Task: TASK-0279 AC-02
  test("few eggs: suggestions from the index lead into the import preview", async ({ page }) => {
    await page.goto(FEW);
    await rowsSettled(page, 3);
    const row = page.locator('[data-suggestions="index"]');
    await expect(row).toBeVisible();
    // Paper is installed already; Velocity (signed) comes before the unsigned Forge egg.
    await expect(row.locator("[data-suggestion]")).toHaveCount(2);
    await expect(row.locator("[data-suggestion]").first()).toHaveAttribute(
      "data-suggestion",
      "velocity",
    );
    const importButton = row.locator('[data-suggestion="velocity"]').getByRole("button");
    await importButton.focus();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/\/admin\/eggs\/import\?preview=/);
  });

  // Task: TASK-0279 AC-02
  test("an unreachable index hides the suggestions behind a quiet note", async ({ page }) => {
    await page.goto(INDEX_DOWN);
    await rowsSettled(page, 3);
    await expect(page.locator('[data-suggestions="unreachable"]')).toBeVisible();
    await expect(page.locator('[data-suggestions="index"]')).toHaveCount(0);
    await expect(page.getByRole("alert")).toHaveCount(0);
  });

  // Task: TASK-0279 AC-Q
  test("keyboard: the name link opens the egg and shows focus on the row", async ({ page }) => {
    await page.goto(FEW);
    await rowsSettled(page, 3);
    const link = page.locator("[data-card-link]").first();
    await link.focus();
    const row = page.locator("li[data-egg]:has([data-card-link]:focus-visible)");
    await expect(row).toHaveCount(1);
    await expect(row).toHaveCSS("outline-style", "solid");
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/\/admin\/eggs\/egg_/);
  });

  for (const scheme of ["dark", "light"] as const) {
    for (const [name, path, count] of [
      ["one egg", ONE, 1],
      ["three eggs", FEW, 3],
      ["twelve eggs", MANY, 12],
    ] as const) {
      // Task: TASK-0279 AC-Q
      test(`axe (${scheme}): ${name}`, async ({ page }) => {
        await page.emulateMedia({ colorScheme: scheme });
        await page.goto(path);
        await rowsSettled(page, count);
        await expectNoAxeViolations(page);
      });
    }
  }
});

test.describe("eggs page at 320 CSS px with long German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  for (const [name, path, count] of [
    ["one egg", ONE, 1],
    ["three eggs", FEW, 3],
    ["twelve eggs", MANY, 12],
    ["index unreachable", INDEX_DOWN, 3],
  ] as const) {
    // Task: TASK-0279 AC-Q
    test(`no horizontal scroll or clipped text: ${name}`, async ({ page }) => {
      await page.goto(path);
      await rowsSettled(page, count);
      await expectNoHorizontalScroll(page);
      await expectNoTruncation(page);
    });
  }

  // Task: TASK-0279 AC-Q
  test("the German texts address the reader as Sie", async ({ page }) => {
    await page.goto(ONE);
    await expect(page.getByRole("heading", { name: "Beliebt im Egg-Index" })).toBeVisible();
    const text = (await page.locator("main").textContent()) ?? "";
    expect(text).not.toMatch(/\b(du|dein|deine|dich|dir)\b/i);
  });
});

test.describe("eggs page screenshots", () => {
  test.use({ locale: "de-DE" });

  for (const scheme of ["dark", "light"] as const) {
    for (const width of [1440, 390]) {
      for (const [count, path] of [
        [1, ONE],
        [3, FEW],
        [12, MANY],
      ] as const) {
        // Task: TASK-0279 AC-Q
        test(`${count} eggs at ${width} px, ${scheme}`, async ({ page }, testInfo) => {
          test.skip(testInfo.project.name !== "mock", "screenshots once, in Chromium");
          await page.setViewportSize({ width, height: 900 });
          await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
          await page.goto(path);
          await rowsSettled(page, count);
          if (count < 6) await expect(page.locator('[data-suggestions="index"]')).toBeVisible();
          await page.screenshot({
            path: testInfo.outputPath(`eggs-${count}-${width}-${scheme}.png`),
            fullPage: true,
          });
        });
      }
    }
  }
});
