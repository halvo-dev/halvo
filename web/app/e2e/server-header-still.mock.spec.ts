import { expect, type Page, test } from "@playwright/test";

// Review r4 findings 2 and 4 (TASK-0640): the tabs of a server page stand still
// while a power command runs, ends and fails, and suspending the server from
// far down the settings does not throw the page up.

const FIXED_NOW = new Date("2026-11-23T10:00:00Z");
const LOBBY = "/servers/srv_01jd0000000000000000000001";

/** Records every top edge the tab row takes, frame by frame. */
async function watchTabs(page: Page) {
  await page.evaluate(() => {
    const seen = new Set<number>();
    (window as unknown as { __tops: Set<number> }).__tops = seen;
    const look = () => {
      const tabs = document.querySelector("nav ul li a[href*='/files']")?.closest("nav");
      if (tabs) seen.add(Math.round(tabs.getBoundingClientRect().top));
      requestAnimationFrame(look);
    };
    look();
  });
}
const tops = (page: Page) =>
  page.evaluate(() => [...(window as unknown as { __tops: Set<number> }).__tops]);

for (const { name, width, height, locale } of [
  { name: "1440", width: 1440, height: 900, locale: "de-DE" },
  { name: "768", width: 768, height: 1024, locale: "de-DE" },
  { name: "390", width: 390, height: 844, locale: "de-DE" },
]) {
  test.describe(`${name} px`, () => {
    test.use({ viewport: { width, height }, locale });

    test("restart, stop and start leave the tabs where they are", async ({ page }) => {
      await page.clock.setFixedTime(FIXED_NOW);
      await page.goto(`${LOBBY}?mock=servers`);
      const controls = page.locator("[data-state-panel]");
      await expect(controls.getByRole("button", { name: "Stoppen" })).toBeVisible();
      await page.evaluate(() => document.fonts.ready);
      await watchTabs(page);
      const line = page.locator("[data-power-status]");
      await controls.getByRole("button", { name: "Neu starten" }).click();
      await expect(line).toHaveText("Der Server wurde neu gestartet.", { timeout: 15_000 });
      await controls.getByRole("button", { name: "Stoppen" }).click();
      await expect(line).toHaveText("Der Server ist gestoppt.", { timeout: 15_000 });
      await controls.getByRole("button", { name: "Starten" }).click();
      await expect(line).toHaveText("Der Server läuft.", { timeout: 15_000 });
      expect(await tops(page)).toHaveLength(1);
    });
  });
}

test("a refused command leaves the tabs where they are", async ({ page }) => {
  await page.clock.setFixedTime(FIXED_NOW);
  await page.goto(`${LOBBY}?mock=servers`);
  const controls = page.locator("[data-state-panel]");
  await expect(controls.getByRole("button", { name: "Stop" })).toBeVisible();
  await page.evaluate(() => document.fonts.ready);
  await page.evaluate(() => {
    const original = window.fetch.bind(window);
    window.fetch = async (...args: Parameters<typeof fetch>) => {
      const url = typeof args[0] === "string" ? args[0] : String((args[0] as Request).url);
      if (!url.endsWith("/power")) return original(...args);
      return new Response(
        JSON.stringify({
          type: "urn:halvo:problem:node_offline",
          title: "x",
          status: 409,
          code: "node_offline",
        }),
        { status: 409, headers: { "Content-Type": "application/problem+json" } },
      );
    };
  });
  await watchTabs(page);
  await controls.getByRole("button", { name: "Stop" }).click();
  await expect(page.getByRole("alert")).toContainText("The node is offline.");
  await page.getByRole("button", { name: "Dismiss" }).click();
  await expect(page.getByRole("alert")).toHaveCount(0);
  expect(await tops(page)).toHaveLength(1);
});

for (const { width, height } of [
  { width: 1440, height: 900 },
  { width: 390, height: 844 },
]) {
  test.describe(`${width} px`, () => {
    test.use({ viewport: { width, height }, locale: "de-DE" });

    // The reason beside the buttons was laid out one pixel wide for a frame: the
    // document grew by 800 px, shrank again, and the browser followed only that.
    test("suspending the server does not throw the page up", async ({ page }) => {
      await page.emulateMedia({ reducedMotion: "reduce" });
      await page.goto(`${LOBBY}/settings?mock=servers`);
      await page.getByRole("switch", { name: "Admin-Bereiche anzeigen" }).click();
      await page.getByRole("button", { name: "Sperren", exact: true }).click();
      const dialog = page.getByRole("alertdialog");
      await expect(dialog).toBeVisible();
      const before = await page.evaluate(() => window.scrollY);
      expect(before).toBeGreaterThan(800);
      await dialog.getByRole("button", { name: "Sperren" }).click();
      await expect(dialog).toHaveCount(0);
      const unsuspend = page.getByRole("button", { name: "Sperre aufheben", exact: true });
      await expect(unsuspend).toBeInViewport();
      expect(await page.evaluate(() => window.scrollY)).toBeGreaterThanOrEqual(before);
    });
  });
}
