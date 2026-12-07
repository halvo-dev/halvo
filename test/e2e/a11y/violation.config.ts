import { defineConfig } from "@playwright/test";

// Deliberately failing process fixture, invoked only by fixtures.sh, which
// requires a non-zero exit and the specific Axe diagnosis.
export default defineConfig({
  testDir: "./fixtures",
  testMatch: /violation\.spec\.ts$/,
  forbidOnly: true,
  retries: 0,
  workers: 1,
  outputDir: "../../../.task/release-gates/a11y-violation",
  reporter: "list",
  use: { browserName: "chromium", trace: "off", screenshot: "off", video: "off" },
});
