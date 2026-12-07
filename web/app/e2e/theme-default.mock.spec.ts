// TASK-0262 AC-01: dark ("Nachtrelief") is the default theme. A fresh visit
// paints dark from the first frame (index.html ships <html class="dark">, no
// inline script under the CSP), even when the system prefers light; a stored
// choice still wins. The other suites store "System" (playwright.config.ts).
import { expect, test } from "@playwright/test";
import { recordCspViolations, unexpectedCspViolations } from "./helpers";

test.describe("fresh visit", () => {
  test.use({ storageState: { cookies: [], origins: [] }, colorScheme: "light" });

  test("paints dark from the first frame, even under prefers-color-scheme: light", async ({
    page,
  }) => {
    const violations = await recordCspViolations(page);
    // The document as the server sends it, before any script ran.
    const response = await page.request.get("/login?mock=fresh");
    expect(await response.text()).toMatch(/<html lang="[a-z]+" class="dark">/);

    await page.goto("/login?mock=fresh");
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
    await expect(page.locator("html")).toHaveClass(/\bdark\b/);
    // The page ground is the night, not the paper.
    await expect(page.locator("body")).toHaveCSS("background-color", "rgb(10, 15, 19)");
    expect(unexpectedCspViolations(await violations())).toEqual([]);
  });

  test("a stored light choice still wins", async ({ page }) => {
    await page.addInitScript(() => window.localStorage.setItem("halvo.theme", "light"));
    await page.goto("/login?mock=fresh");
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
    await expect(page.locator("html")).not.toHaveClass(/\bdark\b/);
    await expect(page.locator("body")).toHaveCSS("background-color", "rgb(243, 241, 236)");
  });
});
