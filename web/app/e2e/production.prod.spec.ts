import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { expect, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { recordCspViolations } from "./helpers";

// The production project serves a fresh `vite build` (playwright.config.ts).
const distDir = join(import.meta.dirname, "..", "dist");
const assetsDir = join(distDir, "assets");

test("the production bundle contains no mocks", () => {
  expect(readdirSync(distDir)).not.toContain("mockServiceWorker.js");
  const scripts = readdirSync(assetsDir).filter((file) => file.endsWith(".js"));
  expect(scripts.length).toBeGreaterThan(0);
  for (const file of scripts) {
    const source = readFileSync(join(assetsDir, file), "utf8");
    expect(source, file).not.toContain("mockServiceWorker");
    expect(source, file).not.toContain("mock-daemon");
    expect(source, file).not.toContain("correct horse battery staple");
    expect(source, file).not.toContain("EXAMPLE-NOT-A-REAL-TOKEN");
    expect(source, file).not.toMatch(/\bdemo\b/);
  }
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`axe: /login has no violations and no CSP violations (${colorScheme})`, async ({ page }) => {
    const violations = await recordCspViolations(page);
    await page.emulateMedia({ colorScheme });
    await page.goto("/login");
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
    await expectNoAxeViolations(page);
    await page.getByRole("button", { name: "Sign in", exact: true }).click();
    await expect(page.getByText("Enter your password.")).toBeVisible();
    await expectNoAxeViolations(page);
    expect(await violations()).toEqual([]);
  });
}

test.describe("reflow at 320 CSS px with long German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  test("/login does not scroll horizontally", async ({ page }) => {
    await page.goto("/login");
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
    await expectNoHorizontalScroll(page);
  });
});

// TASK-0187 (audit WEB-02): the catalogs are chunks of their own; a page load
// fetches only the catalog of its language, and renders in it from the start.
for (const { locale, own, other, signIn } of [
  {
    locale: "en-US",
    own: "Enter your password.",
    other: "Geben Sie Ihr Passwort ein.",
    signIn: "Sign in",
  },
  {
    locale: "de-DE",
    own: "Geben Sie Ihr Passwort ein.",
    other: "Enter your password.",
    signIn: "Anmelden",
  },
]) {
  test.describe(`catalog of ${locale}`, () => {
    test.use({ locale });

    test("loads only its own catalog, outside the entry chunk", async ({ page }) => {
      const scripts: Promise<string>[] = [];
      page.on("response", (response) => {
        if (response.url().endsWith(".js")) scripts.push(response.text());
      });
      await page.goto("/login");
      await expect(page.getByRole("button", { name: signIn, exact: true })).toBeVisible();
      // A script that is still on its way when the test ends has no text to read.
      await page.waitForLoadState("networkidle");
      const loaded = await Promise.all(scripts);
      expect(loaded.filter((source) => source.includes(own))).toHaveLength(1);
      expect(loaded.filter((source) => source.includes(other))).toHaveLength(0);
      const index = readFileSync(join(distDir, "index.html"), "utf8");
      const entry = /<script type="module" crossorigin src="\/(assets\/[^"]+\.js)"/.exec(
        index,
      )?.[1];
      expect(entry).toBeDefined();
      const entrySource = readFileSync(join(distDir, entry ?? ""), "utf8");
      expect(entrySource).not.toContain(own);
      expect(entrySource).not.toContain(other);
    });
  });
}
