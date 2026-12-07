// Task: TASK-0437 AC-04
// Compare the retained, pre-change mock build (4399) with production (4398)
// replaying the same fixtures. No screenshots are retained: PNGs are compared
// in memory; the performance run retains the representative mobile captures.
// Usage: node scripts/measure-layout.mjs <artifact directory>
import { readFileSync, writeFileSync } from "node:fs";
import { resolve } from "node:path";
import { chromium } from "@playwright/test";

const PROD = Number(process.env.HALVO_E2E_PROD_PORT ?? 4398);
const MOCK = Number(process.env.HALVO_E2E_MOCK_PORT ?? 4399);

const out = resolve(process.argv[2]);
const browser = await chromium.launch();
const results = [];
try {
  for (const [name, path, scenario] of [
    ["login", "/login", "fresh"],
    ["dashboard", "/admin", "servers"],
  ]) {
    const fixtures = JSON.parse(readFileSync(`${out}/after-${name}-fixtures.json`, "utf8"));
    for (const [width, height] of [
      [1440, 900],
      [1280, 800],
      [390, 844],
    ]) {
      const measurements = [];
      const pictures = [];
      for (const phase of ["before", "after"]) {
        const context = await browser.newContext({
          viewport: { width, height },
          locale: "en-US",
          reducedMotion: "reduce",
          colorScheme: "dark",
          serviceWorkers: phase === "after" ? "block" : "allow",
        });
        if (phase === "after") {
          await context.route("**/api/**", async (route) => {
            const url = new URL(route.request().url());
            await route.fulfill(
              fixtures[url.pathname + url.search] ?? {
                status: 404,
                contentType: "application/json",
                body: "{}",
              },
            );
          });
        }
        const page = await context.newPage();
        await page.goto(
          phase === "before"
            ? `http://localhost:${MOCK}${path}?mock=${scenario}`
            : `http://localhost:${PROD}${path}?mock=${scenario}`,
        );
        await page.locator("h1").waitFor();
        await page.waitForLoadState("networkidle");
        await page.evaluate(() => document.fonts.ready);
        // Match the source URL (including inert query keys) so Link's
        // active-search state agrees, and wait for finite entry motion.
        await page.waitForFunction(() =>
          document
            .getAnimations()
            .every(
              (animation) =>
                animation.playState !== "running" ||
                animation.effect?.getComputedTiming().iterations === Number.POSITIVE_INFINITY,
            ),
        );
        measurements.push({
          phase,
          ...(await page.evaluate(() => ({
            h1: document.querySelector("h1")?.textContent,
            scrollHeight: document.documentElement.scrollHeight,
            innerHeight,
            ratio: document.documentElement.scrollHeight / innerHeight,
            overflow: document.documentElement.scrollWidth - innerWidth,
          }))),
        });
        pictures.push(await page.screenshot({ fullPage: true }));
        await context.close();
      }
      results.push({
        name,
        width,
        height,
        measurements,
        identicalPng: pictures[0].equals(pictures[1]),
      });
      if (!pictures[0].equals(pictures[1])) {
        writeFileSync(`${out}/layout-${name}-${width}-before.png`, pictures[0]);
        writeFileSync(`${out}/layout-${name}-${width}-after.png`, pictures[1]);
      }
    }
  }
  writeFileSync(`${out}/layout.json`, JSON.stringify(results, null, 2));
  console.log(JSON.stringify(results));
  if (
    results.some(
      (result) =>
        result.measurements.some((measurement) => measurement.overflow > 0) ||
        result.measurements[0].scrollHeight !== result.measurements[1].scrollHeight ||
        !result.identicalPng,
    )
  ) {
    process.exitCode = 1;
  }
} finally {
  await browser.close();
}
