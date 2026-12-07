import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { defineConfig, devices } from "@playwright/test";

// Parallel worktrees run their own preview servers: HALVO_E2E_PROD_PORT and
// HALVO_E2E_MOCK_PORT move them off the defaults so they do not collide.
const PROD_PORT = Number(process.env.HALVO_E2E_PROD_PORT ?? 4173);
const MOCK_PORT = Number(process.env.HALVO_E2E_MOCK_PORT ?? 4174);

/**
 * TASK-0262: the app defaults to the dark theme. The suites run their light
 * and dark checks through `emulateMedia({ colorScheme })`, so their browser
 * starts with the stored "System" preference and follows it. A spec that needs
 * a fresh visit overrides `storageState` (theme-default.mock.spec.ts).
 */
function systemTheme(port: number) {
  return {
    cookies: [],
    origins: [
      {
        origin: `http://localhost:${port}`,
        localStorage: [{ name: "halvo.theme", value: "system" }],
      },
    ],
  };
}
const MOCK_STORAGE = systemTheme(MOCK_PORT);

/**
 * TASK-0285: on macOS 27 Playwright's Firefox exits with "Could not find
 * profile folder" when started from a terminal, editor or agent without Full
 * Disk Access: besides the `-profile` folder, Gecko looks up the app-data
 * folder `~/Library/Application Support/Firefox`, which TCC protects
 * (microsoft/playwright#42768). With `CFFIXED_USER_HOME` set to an empty
 * temporary folder, CoreFoundation resolves that lookup inside a folder the
 * run owns. Other platforms are unchanged. Remove this once a bundled
 * Firefox launches on macOS without it (check: `pnpm exec playwright test
 * --project=mock-firefox` from a shell without Full Disk Access).
 */
function firefoxLaunchOptions(): { env?: Record<string, string> } {
  if (process.platform !== "darwin") return {};
  const env: Record<string, string> = {};
  for (const [key, value] of Object.entries(process.env)) {
    if (value !== undefined) env[key] = value;
  }
  env.CFFIXED_USER_HOME = mkdtempSync(join(tmpdir(), "halvo-pw-firefox-home-"));
  return { env };
}

export default defineConfig({
  testDir: "./e2e",
  fullyParallel: true,
  forbidOnly: process.env.CI !== undefined,
  retries: 0,
  reporter: process.env.CI !== undefined ? "github" : "list",
  use: {
    trace: "retain-on-failure",
    locale: "en-US",
  },
  projects: [
    {
      // The production bundle, as the Go binary will serve it (no panel behind it).
      name: "production",
      testMatch: /\.prod\.spec\.ts$/,
      use: {
        ...devices["Desktop Chrome"],
        baseURL: `http://localhost:${PROD_PORT}`,
        storageState: systemTheme(PROD_PORT),
      },
    },
    {
      // The same app built with `--mode mock`: MSW stands in for the panel and
      // the daemon console (src/mocks/), so every page and state can be driven.
      name: "mock",
      testMatch: /\.mock\.spec\.ts$/,
      use: {
        ...devices["Desktop Chrome"],
        baseURL: `http://localhost:${MOCK_PORT}`,
        storageState: MOCK_STORAGE,
      },
    },
    // The editor in its shadow root must work under the CSP in every engine
    // (SPEC-0003 AC-42, D39): the same spec in WebKit and Firefox.
    {
      name: "mock-webkit",
      testMatch: /editor\.mock\.spec\.ts$/,
      use: {
        ...devices["Desktop Safari"],
        baseURL: `http://localhost:${MOCK_PORT}`,
        storageState: MOCK_STORAGE,
      },
    },
    // SPEC-0013 D18 (TASK-0125): the layout specs again under the test-only
    // pseudo-locale en-XA (+40 % length, accents), to catch truncated text.
    {
      name: "mock-en-XA",
      testMatch: /(features|notifications)\.mock\.spec\.ts$/,
      use: {
        ...devices["Desktop Chrome"],
        baseURL: `http://localhost:${MOCK_PORT}`,
        storageState: MOCK_STORAGE,
        locale: "en-XA",
      },
    },
    {
      name: "mock-firefox",
      testMatch: /editor\.mock\.spec\.ts$/,
      use: {
        ...devices["Desktop Firefox"],
        baseURL: `http://localhost:${MOCK_PORT}`,
        storageState: MOCK_STORAGE,
        launchOptions: firefoxLaunchOptions(),
      },
    },
  ],
  webServer: [
    {
      // Always a fresh build: production-gate.prod.spec.ts also inspects dist/.
      command: `vite build && vite preview --port ${PROD_PORT} --strictPort`,
      url: `http://localhost:${PROD_PORT}`,
      reuseExistingServer: false,
      timeout: 120_000,
    },
    {
      command: `vite build --mode mock --outDir dist-mock && vite preview --mode mock --outDir dist-mock --port ${MOCK_PORT} --strictPort`,
      url: `http://localhost:${MOCK_PORT}`,
      reuseExistingServer: false,
      timeout: 120_000,
    },
  ],
});
