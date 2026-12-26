import { defineConfig } from "@playwright/test";
import app from "../../../web/app/playwright.config";

// Existing German-only cases use the canonical project name to avoid
// duplicating them in the pseudo-locale/browser projects. Preserve that name
// and its device profile so the release gate cannot silently skip those cases.
const mock = app.projects?.find((project) => project.name === "mock");
const production = app.projects?.find((project) => project.name === "production");
if (!mock || !production) throw new Error("The app's mock and production projects are required");

// TASK-0630: CI also runs the editor tests in WebKit and Firefox
// (HALVO_A11Y_ENGINES=all, in every part, or the parts would not fit
// together). They come first in the list, so part 1 gets them; CI installs
// the two browsers only there, and a test without its browser fails.
const engines: string[] = [];
if (process.env.HALVO_A11Y_ENGINES === "all") engines.push("mock-webkit", "mock-firefox");
else if (process.env.HALVO_A11Y_ENGINES) throw new Error('HALVO_A11Y_ENGINES must be "all" or unset');
const editors = engines.map((name) => {
  const project = app.projects?.find((candidate) => candidate.name === name);
  if (!project) throw new Error(`The app's project ${name} is required`);
  return { ...project, testDir: "../../../web/app/e2e" };
});

// Reuse every existing mock flow, including its dialog, focus, keyboard,
// loading/error/permission, German reflow and reduced-motion assertions.
// No grep, changed-files filter or environment skip can narrow this gate.
// TASK-0319 (AC-03): ~1300 tests outgrew the job's 45 minutes with two
// workers that each ran whole files (a11y.mock.spec.ts alone holds ~150
// tests). Tests are spread one by one, like the app's own config, on four
// workers: the CPU quota of the halvo-ci runner (maintainer runner notes).
export default defineConfig({
  forbidOnly: true,
  fullyParallel: true,
  retries: 0,
  workers: 4,
  timeout: 60_000,
  expect: { timeout: 10_000 },
  // The report holds the traces of failed tests; CI keeps it for a week. The
  // tests see mock data only. In CI Playwright adds public data of the commit
  // (author with e-mail address, message), the pull request and the run.
  reporter: [
    ["list"],
    ["html", { outputFolder: "../../../.task/release-gates/a11y-report", open: "never" }],
  ],
  outputDir: "../../../.task/release-gates/a11y-results",
  use: { locale: "en-US", trace: "retain-on-failure", screenshot: "off", video: "off" },
  webServer: Array.isArray(app.webServer)
    ? app.webServer.map((server) => ({
        ...server,
        cwd: "../../../web/app",
        command: server.command.replaceAll("vite ", "pnpm exec vite "),
      }))
    : [],
  projects: [
    ...editors,
    {
      ...mock,
      testDir: "../../../web/app/e2e",
    },
    {
      ...production,
      testDir: "../../../web/app/e2e",
    },
    {
      name: "release-route-registry",
      testDir: ".",
      testMatch: /routes\.spec\.ts$/,
      // The app config's mock server (HALVO_E2E_MOCK_PORT moves it off 4174).
      use: {
        browserName: "chromium",
        baseURL: `http://localhost:${process.env.HALVO_E2E_MOCK_PORT ?? 4174}`,
      },
    },
  ],
});
