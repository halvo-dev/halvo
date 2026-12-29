import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { expect, test } from "@playwright/test";
import { LOGIN_BYTES_LIMITS } from "../scripts/entry-budget";

// Task: TASK-0437 AC-03
test("downloads the login component while the language catalog is still loading", async ({
  page,
}) => {
  const loginRequested = page.waitForRequest(/\/assets\/login-[\w-]+\.js$/);
  await page.route("**/assets/messages-*.js", async (route) => {
    await loginRequested;
    await route.continue();
  });
  await page.goto("/login");
  await expect(page.locator("input[name=password]")).toBeVisible();
});

for (const locale of ["en-US", "de-DE"]) {
  test.describe(`cold production login (${locale})`, () => {
    test.use({ locale });

    // Task: TASK-0437 AC-01
    // Task: TASK-0437 AC-02
    // Task: TASK-0437 AC-04
    test("keeps the decoded entry and actual script requests within budget", async ({ page }) => {
      const scripts: string[] = [];
      const decodedScripts: Promise<number>[] = [];
      page.on("request", (request) => {
        if (request.resourceType() === "script") scripts.push(request.url());
      });
      page.on("response", (response) => {
        // TASK-0690: the texts of the signed-in pages follow in the background.
        if (response.url().includes("/messages-signed-in-")) return;
        if (response.request().resourceType() === "script") {
          decodedScripts.push(response.body().then((body) => body.byteLength));
        }
      });
      await page.goto("/login");
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await expect(page.locator("input[name=password]")).toBeVisible();
      // This production preview has no backend. Wait for the rendered
      // captcha failure, rather than coupling readiness to network silence.
      await expect(page.locator('[data-captcha-state="failed"]')).toBeVisible();
      expect(scripts.length).toBeGreaterThan(0);
      expect(scripts.length).toBeLessThanOrEqual(40);
      const decodedBytes = (await Promise.all(decodedScripts)).reduce(
        (sum, bytes) => sum + bytes,
        0,
      );
      expect(decodedBytes).toBeGreaterThan(0);
      expect(decodedBytes).toBeLessThanOrEqual(
        LOGIN_BYTES_LIMITS[locale === "en-US" ? "en" : "de"],
      );
      const dist = join(import.meta.dirname, "..", "dist");
      const html = readFileSync(join(dist, "index.html"), "utf8");
      const entry = /<script type="module" crossorigin src="\/([^"]+\.js)"/.exec(html)?.[1];
      expect(entry).toBeDefined();
      if (entry === undefined) throw new Error("Production module entry missing");
      expect(readFileSync(join(dist, entry)).byteLength).toBeLessThanOrEqual(350_000);
      const application = readdirSync(join(dist, "assets")).find((file) =>
        /^-app-entry-[\w-]+\.js$/.test(file),
      );
      if (application === undefined) throw new Error("Application chunk missing");
      expect(html).toContain(`href="/assets/${application}"`);
      expect(readFileSync(join(dist, "assets", application)).byteLength).toBeLessThanOrEqual(
        350_000,
      );
    });
  });
}
