import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: ".",
  testMatch: /fixtures\.spec\.ts$/,
  forbidOnly: true,
  retries: 0,
  workers: 1,
  outputDir: "../../../.task/release-gates/a11y-fixtures",
  reporter: "list",
  use: { browserName: "chromium", trace: "off", screenshot: "off", video: "off" },
});
