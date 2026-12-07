// Task: TASK-0437 AC-03
// Run after measure-entry.mjs, with production on 4398 and port 4399 free.
// Uses the audit's Lighthouse 13.6.0 defaults (mobile simulated throttling).
// Usage: CHROME_PATH=<Chromium executable> node scripts/measure-lighthouse.mjs <artifact directory> [after]
import { spawn } from "node:child_process";
import { readFileSync } from "node:fs";
import { createServer, get } from "node:http";
import { resolve } from "node:path";

const PROD = Number(process.env.HALVO_E2E_PROD_PORT ?? 4398);
const MOCK = Number(process.env.HALVO_E2E_MOCK_PORT ?? 4399);

const out = resolve(process.argv[2]);
const label = process.argv[3] ?? "after";
for (const [name, path] of [
  ["login", "/login"],
  ["dashboard", "/admin"],
]) {
  const fixtures = JSON.parse(readFileSync(`${out}/${label}-${name}-fixtures.json`, "utf8"));
  const server = createServer((request, response) => {
    try {
      const fixture = fixtures[request.url];
      if (request.url.startsWith("/api/")) {
        response.writeHead(fixture?.status ?? 404, {
          "Content-Type": fixture?.contentType ?? "application/json",
        });
        response.end(fixture?.body ?? '{"code":"not_found"}');
        return;
      }
      // Forward raw bytes, including Vite's gzip encoding, so the proxy
      // does not change the transfer sizes used by Lighthouse simulation.
      get(`http://localhost:${PROD}${request.url}`, { headers: request.headers }, (upstream) => {
        response.writeHead(upstream.statusCode ?? 502, upstream.headers);
        upstream.pipe(response);
      }).on("error", (error) => {
        response.writeHead(502);
        response.end(String(error));
      });
    } catch (error) {
      response.writeHead(502);
      response.end(String(error));
    }
  });
  await new Promise((resolve, reject) => {
    server.once("error", reject);
    server.listen(MOCK, "localhost", resolve);
  });
  try {
    const child = spawn(
      "pnpx",
      [
        "lighthouse@13.6.0",
        `http://localhost:${MOCK}${path}`,
        "--chrome-flags=--headless --no-sandbox",
        "--only-categories=performance,accessibility,best-practices",
        "--output=json",
        `--output-path=${out}/${label}-lighthouse-${name}.json`,
        "--quiet",
      ],
      { stdio: "inherit" },
    );
    const code = await new Promise((resolve, reject) => {
      child.once("error", reject);
      child.once("exit", resolve);
    });
    if (code !== 0) throw new Error(`Lighthouse ${name} failed: exit ${code}`);
    const report = JSON.parse(readFileSync(`${out}/${label}-lighthouse-${name}.json`, "utf8"));
    if (!report.audits["largest-contentful-paint"].numericValue)
      throw new Error(`Lighthouse ${name} did not measure LCP`);
    console.log(
      JSON.stringify({
        name,
        lcp: report.audits["largest-contentful-paint"].numericValue,
        tbt: report.audits["total-blocking-time"].numericValue,
        cls: report.audits["cumulative-layout-shift"].numericValue,
        performance: report.categories.performance.score,
      }),
    );
  } finally {
    await new Promise((resolve) => server.close(resolve));
  }
}
