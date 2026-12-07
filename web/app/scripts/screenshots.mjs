// Captures the documentation screenshots in docs/screenshots/ from the MSW-backed
// preview, so no real token ever appears in them (the mock tokens are visibly fake).
// Needs: `pnpm exec vite build --mode mock --outDir dist-mock &&
//         pnpm exec vite preview --mode mock --outDir dist-mock --port 4174`.
import { mkdirSync } from "node:fs";
import { chromium } from "@playwright/test";

const baseURL = process.env.BASE_URL ?? "http://localhost:4174";
const outDir = new URL("../docs/screenshots/", import.meta.url).pathname;
mkdirSync(outDir, { recursive: true });

const pages = [
  { name: "login", path: "/login?mock=fresh", ready: async () => {} },
  {
    name: "servers",
    path: "/servers?mock=servers",
    ready: async (page) => page.getByRole("link", { name: "Lobby" }).waitFor(),
  },
  {
    name: "nodes",
    path: "/admin/nodes?mock=servers",
    ready: async (page) => {
      await page.getByRole("button", { name: "New enrollment token for node-1" }).click();
      await page.getByTestId("enrollment-command").waitFor();
    },
  },
  {
    name: "server-new",
    path: "/admin/servers/new?mock=servers",
    ready: async (page) => page.getByLabel("Node").waitFor(),
  },
  {
    name: "server-console",
    path: "/servers/srv_01jd0000000000000000000001?mock=servers",
    ready: async (page) => {
      await page.getByText("Halvo test server ready").first().waitFor();
      await page.getByLabel("Console command").fill("hello");
      await page.keyboard.press("Enter");
      await page.getByText("echo: hello").first().waitFor();
    },
  },
  // SPEC-0004 (TASK-0034): node page, server resources, create form and resource dialog.
  {
    name: "node",
    path: "/admin/nodes/node_01jd0000000000000000000001?mock=servers",
    ready: async (page) => page.getByText("Hard disk quotas active").waitFor(),
  },
  {
    name: "node-offline",
    path: "/admin/nodes/node_01jd0000000000000000000002?mock=servers",
    ready: async (page) => page.getByText("The node is offline").waitFor(),
  },
  {
    name: "server-resources",
    path: "/servers/srv_01jd0000000000000000000002?mock=servers",
    ready: async (page) => page.getByText("Out of memory", { exact: true }).waitFor(),
  },
  {
    name: "server-new-resources",
    path: "/admin/servers/new?mock=servers",
    ready: async (page) => {
      await page.getByLabel("Node").selectOption({ label: "node-1" });
      await page.getByText(/can become dedicated/).waitFor();
      await page.getByLabel("CPU mode").selectOption("dedicated");
    },
  },
  {
    name: "server-resource-dialog",
    path: "/admin/servers/srv_01jd0000000000000000000001?mock=servers",
    ready: async (page) => {
      await page.getByRole("button", { name: "Edit resources" }).click();
      await page.getByRole("dialog").waitFor();
    },
  },
  // SPEC-0003 (TASK-0025): file manager, editor and account page.
  {
    name: "server-files",
    path: "/servers/srv_01jd0000000000000000000001/files?path=.&mock=servers",
    ready: async (page) => {
      await page.getByRole("link", { name: "plugins" }).waitFor();
      await page.getByRole("checkbox", { name: "Select plugins" }).check();
    },
  },
  {
    name: "file-editor",
    path: "/servers/srv_01jd0000000000000000000001/files/edit?path=server.properties&mock=servers",
    ready: async (page) => page.locator(".cm-content").waitFor(),
  },
  {
    name: "account",
    path: "/account?mock=servers",
    ready: async (page) => page.getByLabel("Current password").waitFor(),
  },
  // SPEC-0005 (TASK-0045): client network, subusers, startup, settings and the
  // suspended server; admin server list, server page, delete dialog and node allocations.
  {
    name: "server-network",
    path: "/servers/srv_01jd0000000000000000000001/network?mock=servers",
    ready: async (page) => page.getByText("Primary", { exact: true }).waitFor(),
  },
  {
    name: "server-subusers",
    path: "/servers/srv_01jd0000000000000000000001/subusers?mock=servers",
    ready: async (page) => page.getByText("player@example.com").waitFor(),
  },
  {
    name: "server-subuser-invite",
    path: "/servers/srv_01jd0000000000000000000001/subusers?mock=servers",
    ready: async (page) => {
      await page.getByRole("button", { name: "Invite a subuser" }).click();
      await page.getByRole("dialog").waitFor();
    },
  },
  {
    name: "server-subuser-self",
    path: "/servers/srv_01jd0000000000000000000001/subusers?mock=subuser",
    ready: async (page) => page.getByRole("region", { name: "Your access" }).waitFor(),
  },
  {
    name: "server-startup",
    path: "/servers/srv_01jd0000000000000000000001/startup?mock=servers",
    ready: async (page) => page.getByRole("region", { name: "Variables" }).waitFor(),
  },
  {
    name: "server-settings",
    path: "/servers/srv_01jd0000000000000000000001/settings?mock=servers",
    ready: async (page) => page.getByRole("textbox", { name: "Description" }).waitFor(),
  },
  {
    name: "server-suspended",
    path: "/servers/srv_01jd0000000000000000000001?mock=suspended",
    ready: async (page) => page.getByText("This server is suspended").waitFor(),
  },
  {
    name: "admin-servers",
    path: "/admin/servers?mock=servers",
    ready: async (page) => page.getByRole("link", { name: "Lobby" }).waitFor(),
  },
  {
    name: "admin-server-core-ops",
    path: "/admin/servers/srv_01jd0000000000000000000001?mock=servers",
    ready: async (page) => page.getByRole("region", { name: "Lifecycle" }).waitFor(),
  },
  {
    name: "admin-server-delete",
    path: "/admin/servers/srv_01jd0000000000000000000001?mock=servers",
    ready: async (page) => {
      await page.getByRole("button", { name: "Delete server" }).click();
      await page.getByRole("alertdialog").waitFor();
    },
  },
  {
    name: "node-allocations",
    path: "/admin/nodes/node_01jd0000000000000000000001/allocations?mock=servers",
    ready: async (page) => page.getByRole("list", { name: "Allocations of node-1" }).waitFor(),
  },
  // SPEC-0006 (TASK-0058): server backups with every state and the restore
  // dialog, the admin backup list, targets, suspicious data and recovery.
  {
    name: "server-backups",
    path: "/servers/srv_01jd0000000000000000000001/backups?mock=servers",
    ready: async (page) => page.getByRole("list", { name: "Backups of Lobby" }).waitFor(),
  },
  {
    name: "server-backup-restore",
    path: "/servers/srv_01jd0000000000000000000001/backups?mock=servers",
    ready: async (page) => {
      await page.getByRole("button", { name: "Restore Before the 1.21 update" }).click();
      await page.getByLabel("Replace", { exact: true }).check();
    },
  },
  {
    name: "admin-backups",
    path: "/admin/backups?mock=servers",
    ready: async (page) => page.locator("[data-badge=orphaned]").first().waitFor(),
  },
  {
    name: "backup-targets",
    path: "/admin/backups/targets?mock=servers",
    ready: async (page) => page.getByRole("article", { name: "S3 Hetzner" }).waitFor(),
  },
  {
    name: "backup-suspicious",
    path: "/admin/backups/suspicious?mock=servers",
    ready: async (page) => page.getByRole("article", { name: "Unknown path" }).waitFor(),
  },
  {
    name: "backup-recovery",
    path: "/admin/backups/recovery?mock=servers",
    ready: async (page) =>
      page.getByRole("region", { name: "Rotation of the recovery words" }).waitFor(),
  },
];
// ONLY=<prefix,…> captures just the named pages (keeps the other images unchanged).
const only = process.env.ONLY?.split(",").filter((prefix) => prefix !== "");
const selected =
  only === undefined ? pages : pages.filter(({ name }) => only.some((p) => name.startsWith(p)));
const widths = [1280, 320];
const schemes = ["light", "dark"];

const browser = await chromium.launch();
for (const colorScheme of schemes) {
  for (const width of widths) {
    const context = await browser.newContext({
      viewport: { width, height: width === 320 ? 640 : 800 },
      colorScheme,
      locale: "en-US",
      reducedMotion: "reduce",
    });
    const page = await context.newPage();
    for (const { name, path, ready } of selected) {
      await page.goto(baseURL + path);
      await page.getByRole("heading", { level: 1 }).waitFor();
      await ready(page);
      const file = `${outDir}${name}-${colorScheme}-${width}.png`;
      await page.screenshot({ path: file, fullPage: true });
      console.log(file);
    }
    await context.close();
  }
}
// Egg editor and import preview in both languages (TASK-0019 Definition of Done).
const eggPages = [
  {
    name: "egg-editor",
    path: "/admin/eggs/egg_01jd0000000000000000000002?mock=servers",
    ready: async (page) => page.locator("textarea").first().waitFor(),
  },
  {
    name: "egg-import-preview",
    path: "/admin/eggs/import?mock=servers",
    ready: async (page) => {
      await page.locator('input[type="radio"][value="paste"]').check();
      await page.locator("textarea").fill("error");
      await page.locator('button[type="submit"]').click();
      await page.locator("[data-severity=error]").waitFor();
    },
  },
];
for (const locale of ["en-US", "de-DE"]) {
  for (const width of widths) {
    const context = await browser.newContext({
      viewport: { width, height: width === 320 ? 640 : 800 },
      colorScheme: "light",
      locale,
      reducedMotion: "reduce",
    });
    const page = await context.newPage();
    for (const { name, path, ready } of eggPages.filter(
      ({ name }) => only === undefined || only.some((p) => name.startsWith(p)),
    )) {
      await page.goto(baseURL + path);
      await page.getByRole("heading", { level: 1 }).waitFor();
      await ready(page);
      const file = `${outDir}${name}-${locale.slice(0, 2)}-${width}.png`;
      await page.screenshot({ path: file, fullPage: true });
      console.log(file);
    }
    await context.close();
  }
}
await browser.close();
