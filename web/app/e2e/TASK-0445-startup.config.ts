import { resolve } from "node:path";
import { defineConfig } from "@playwright/test";
import base from "../playwright.config";

const app = resolve(import.meta.dirname, "..");
const configuredServers = base.webServer;
if (configuredServers === undefined) throw new Error("The canonical runner has no web servers");
const servers = Array.isArray(configuredServers) ? configuredServers : [configuredServers];

// Shared-worker builds can exceed the normal 120 s startup budget. Keep the
// fresh builds, test timeouts, projects and assertions of the canonical runner.
export default defineConfig({
  ...base,
  testDir: resolve(app, "e2e"),
  webServer: servers.map((server) => ({ ...server, cwd: app, timeout: 300_000 })),
});
