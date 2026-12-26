import { expect, type Page, test } from "@playwright/test";
import { expectNoHorizontalScroll } from "./axe";

// The one server row of the dashboard, /servers and /admin/servers at every
// width: on a phone the name has the row's width, the state and one named value
// stand below it; nothing leaves its cell or its pill.

const FIXED_NOW = new Date("2026-11-23T10:00:00Z");
const LISTS = [
  { path: "/admin?mock=servers-many", usage: true },
  { path: "/servers?mock=servers-many", usage: true },
  { path: "/admin/servers?mock=servers-many", usage: false },
] as const;

async function open(page: Page, path: string, width: number) {
  await page.setViewportSize({ width, height: 900 });
  await page.clock.setFixedTime(FIXED_NOW);
  await page.goto(path);
  await expect(page.locator("[data-server-row]").first()).toBeVisible();
  await page.evaluate(() => document.fonts.ready);
}

test.describe("in German", () => {
  test.use({ locale: "de-DE" });

  for (const { path, usage } of LISTS) {
    for (const width of [320, 360, 390, 768, 1024, 1280]) {
      test(`${path.split("?")[0]} keeps states and names in place at ${width} px`, async ({
        page,
      }) => {
        await open(page, path, width);
        const report = await page.evaluate(() => {
          const inside = (inner: DOMRect, outer: DOMRect) =>
            inner.left >= outer.left - 0.5 && inner.right <= outer.right + 0.5;
          return [...document.querySelectorAll("[data-server-row]")].map((row) => {
            const box = row.getBoundingClientRect();
            const pill = row.querySelector('[data-variant="pill"]') as HTMLElement;
            // The longest state of the product, whatever the fixture has.
            const words = pill.lastElementChild as HTMLElement;
            words.textContent = "Einrichtung fehlgeschlagen";
            const cell = (pill.closest("td") as HTMLElement).getBoundingClientRect();
            const pillBox = pill.getBoundingClientRect();
            return {
              pillInCell: inside(pillBox, cell) && inside(cell, box),
              wordsInPill: inside(words.getBoundingClientRect(), pillBox),
              nameShare: (row.querySelector("a")?.closest("td")?.offsetWidth ?? 0) / box.width,
            };
          });
        });
        for (const row of report) {
          expect(row.pillInCell).toBe(true);
          expect(row.wordsInPill).toBe(true);
          if (width < 640) expect(row.nameShare).toBeGreaterThan(0.65);
        }
        if (width < 640 && usage) {
          const first = page.locator("[data-server-row]").first();
          await expect(first.getByText("Arbeitsspeicher", { exact: true })).toBeVisible();
        }
        await expectNoHorizontalScroll(page);
      });
    }
  }
});

for (const width of [320, 390, 700, 1024, 1280, 1440]) {
  test(`a running server says its uptime exactly once at ${width} px`, async ({ page }) => {
    await open(page, "/servers?mock=servers", width);
    const row = page.locator("[data-server-row]").first();
    await expect(row.locator("time:visible")).toHaveCount(1);
    await expect(row.locator("time:visible")).toContainText("29 min");
  });
}

test.describe("the usage panel beside a taller neighbour", () => {
  for (const width of [1024, 1440]) {
    test(`fills its height at ${width} px`, async ({ page }) => {
      await open(page, "/admin?mock=servers", width);
      const usage = page.getByRole("region", { name: "Resource usage" });
      await expect(usage.locator("[data-usage-history]")).toBeVisible();
      const gap = await usage.evaluate((panel) => {
        const last = panel.querySelector("[data-usage-base]") as HTMLElement;
        return panel.getBoundingClientRect().bottom - last.getBoundingClientRect().bottom;
      });
      expect(gap).toBeLessThanOrEqual(40);
    });
  }
});
