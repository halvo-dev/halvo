// Playwright configuration of `task e2e:daemon-image` (TASK-0771). Its stack is
// not the one of playwright.config.ts: panel and node run as containers of the
// two Compose recipes (harness/daemon-image.ts). No browser.

import { defineConfig } from "@playwright/test";
import { TEST_RESULTS_DIR } from "./harness/run-state.ts";

export default defineConfig({
  testDir: "./specs",
  testMatch: /daemon-image-online\.spec\.ts$/,
  outputDir: TEST_RESULTS_DIR,
  globalSetup: "./harness/daemon-image.ts",
  workers: 1,
  forbidOnly: process.env.CI !== undefined,
  retries: 0,
  reporter: [["./harness/reporter.ts"]],
  use: { trace: "off", screenshot: "off", video: "off" },
});
