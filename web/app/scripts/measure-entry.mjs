// Task: TASK-0437 AC-03
// Local lab samples, not field p75: the audit's applied CDP conditions.
// Usage: node scripts/measure-entry.mjs <artifact directory> [before|after]
// Serve production on 4398 and the MSW fixture build on 4399 first.
import { mkdirSync, writeFileSync } from "node:fs";
import { resolve } from "node:path";
import { chromium } from "@playwright/test";

const PROD = Number(process.env.HALVO_E2E_PROD_PORT ?? 4398);
const MOCK = Number(process.env.HALVO_E2E_MOCK_PORT ?? 4399);

const out = resolve(process.argv[2]);
const label = process.argv[3] ?? "after";
mkdirSync(out, { recursive: true });
const browser = await chromium.launch();
const result = {
  conditions: {
    browser: browser.version(),
    viewport: "390x844",
    latencyMs: 150,
    downloadBytesPerSec: 204800,
    uploadBytesPerSec: 84000,
    cpuSlowdown: 4,
    cache: "cold context; disabled via CDP",
    api: "local fixture replies; no backend latency",
  },
  measurements: [],
};
try {
  for (const [name, path, scenario] of [
    ["login", "/login", "fresh"],
    ["dashboard", "/admin", "servers"],
  ]) {
    const fixtures = new Map();
    const capture = await browser.newContext();
    const source = await capture.newPage();
    const pending = [];
    source.on("response", (response) => {
      const url = new URL(response.url());
      if (!url.pathname.startsWith("/api/")) return;
      pending.push(
        (async () => {
          fixtures.set(url.pathname + url.search, {
            status: response.status(),
            contentType: response.headers()["content-type"],
            body: await response.body(),
          });
        })(),
      );
    });
    await source.goto(`http://localhost:${MOCK}${path}?mock=${scenario}`);
    await source.locator("h1").waitFor();
    await source.waitForLoadState("networkidle");
    await Promise.all(pending);
    await capture.close();
    writeFileSync(
      `${out}/${label}-${name}-fixtures.json`,
      JSON.stringify(
        Object.fromEntries(
          [...fixtures].map(([key, value]) => [key, { ...value, body: value.body.toString() }]),
        ),
        null,
        2,
      ),
    );

    const context = await browser.newContext({
      viewport: { width: 390, height: 844 },
      locale: "en-US",
      serviceWorkers: "block",
    });
    await context.route("**/api/**", async (route) => {
      const url = new URL(route.request().url());
      await route.fulfill(
        fixtures.get(url.pathname + url.search) ?? {
          status: 404,
          contentType: "application/problem+json",
          body: '{"code":"not_found"}',
        },
      );
    });
    const page = await context.newPage();
    await page.addInitScript(() => {
      window.__entryMetrics = { lcp: [], longtasks: [], shifts: [] };
      for (const [type, key] of [
        ["largest-contentful-paint", "lcp"],
        ["longtask", "longtasks"],
        ["layout-shift", "shifts"],
      ]) {
        new PerformanceObserver((list) => {
          for (const entry of list.getEntries()) {
            if (key === "shifts" && entry.hadRecentInput) continue;
            window.__entryMetrics[key].push({
              time: entry.startTime,
              duration: entry.duration,
              value: entry.value,
            });
          }
        }).observe({ type, buffered: true });
      }
    });
    const cdp = await context.newCDPSession(page);
    await cdp.send("Network.enable");
    await cdp.send("Network.setCacheDisabled", { cacheDisabled: true });
    await cdp.send("Network.emulateNetworkConditions", {
      offline: false,
      latency: 150,
      downloadThroughput: 204800,
      uploadThroughput: 84000,
    });
    await cdp.send("Emulation.setCPUThrottlingRate", { rate: 4 });
    await cdp.send("Tracing.start", {
      categories: "devtools.timeline,blink.user_timing,loading",
      transferMode: "ReturnAsStream",
    });
    await page.goto(`http://localhost:${PROD}${path}`, { timeout: 60000 });
    await page.locator("h1").waitFor({ timeout: 60000 });
    // Same observation window as the audit's applied trace.
    await page.waitForTimeout(5000);
    result.measurements.push({
      name,
      fixtureCount: fixtures.size,
      ...(await page.evaluate(() => ({
        url: location.href,
        h1: document.querySelector("h1")?.textContent,
        metrics: window.__entryMetrics,
        resources: performance.getEntriesByType("resource").map((entry) => ({
          name: entry.name,
          initiatorType: entry.initiatorType,
          transferSize: entry.transferSize,
          decodedBodySize: entry.decodedBodySize,
        })),
        scrollHeight: document.documentElement.scrollHeight,
        innerHeight,
        overflow: document.documentElement.scrollWidth - innerWidth,
      }))),
    });
    const ended = new Promise((resolve) => cdp.once("Tracing.tracingComplete", resolve));
    await cdp.send("Tracing.end");
    const { stream } = await ended;
    let trace = "";
    for (;;) {
      const chunk = await cdp.send("IO.read", { handle: stream });
      trace += chunk.data;
      if (chunk.eof) break;
    }
    await cdp.send("IO.close", { handle: stream });
    writeFileSync(`${out}/${label}-${name}-trace.json`, trace);
    await page.screenshot({ path: `${out}/${label}-${name}.png`, fullPage: true });
    await context.close();
  }
  writeFileSync(`${out}/${label}-applied.json`, JSON.stringify(result, null, 2));
  console.log(
    JSON.stringify(
      result.measurements.map(({ name, metrics, resources }) => ({
        name,
        lcp: metrics.lcp.at(-1)?.time,
        cls: metrics.shifts.reduce((sum, entry) => sum + entry.value, 0),
        scripts: resources.filter((entry) => new URL(entry.name).pathname.endsWith(".js")).length,
      })),
    ),
  );
} finally {
  await browser.close();
}
