// SPEC-0014 AC-10 (TASK-0137 AC 1, negative case 1): the parity remainder in
// the MSW-backed preview — the file manager remainder (copy, search with the
// truncated note, pull with progress, archive and resumable downloads by form
// POST, file_denied), crash-loop and detached states, the outdated node, live
// charts with text alternatives and reduced motion, decimal units from the
// instance, install output for admins (text, never HTML), the crash policy and
// IO weight, node tags with the list filter, orphan containers, locked remote
// settings, the egg re-import warning and auto-deploy by tags. Keyboard only,
// axe in light and dark, reflow at 320 CSS px and long German text.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { pressButton, recordCspViolations, unexpectedCspViolations } from "./helpers";
import { expectNoTruncation } from "./layout";

const LOBBY = "/servers/srv_01jd0000000000000000000001";
const SURVIVAL = "/servers/srv_01jd0000000000000000000002";
const LOBBY_ADMIN = "/admin/servers/srv_01jd0000000000000000000001";
const NODE = "/admin/nodes/node_01jd0000000000000000000001";
const PAPER_EGG = "/admin/eggs/egg_01jd0000000000000000000002";
const MOCK = "mock=parity";

async function openFiles(page: Page, path = ".") {
  await page.goto(`${LOBBY}/files?path=${encodeURIComponent(path)}&${MOCK}`);
  await expect(page.getByRole("table")).toBeVisible();
}

/** Opens a row's action menu and picks an item, with the keyboard. */
/** TASK-0438: "Download from URL" sits in the toolbar's "Upload" menu. */
async function openUploadItem(page: Page, upload: string, item: string) {
  await pressButton(page, upload);
  const entry = page.getByRole("menuitem", { name: item });
  await entry.focus();
  await page.keyboard.press("Enter");
}

async function rowAction(page: Page, entry: string, item: string) {
  const trigger = page.getByRole("button", { name: `Actions for ${entry}` });
  await trigger.focus();
  await page.keyboard.press("Enter");
  const menuItem = page.getByRole("menuitem", { name: item });
  await expect(menuItem).toBeVisible();
  await menuItem.focus();
  await page.keyboard.press("Enter");
}

test.describe("server page", () => {
  // AC: SPEC-0014 AC-10
  test("crash loop, detached console and the last crash", async ({ page }) => {
    await page.goto(`${LOBBY}?${MOCK}`);
    const loop = page.locator("[data-crash-loop]");
    await expect(loop).toContainText("Crash loop: the server stays offline");
    const lastCrash = page.locator("[data-exit-history]");
    await expect(lastCrash).toContainText("Last crash: out of memory");
    await expect(lastCrash).toContainText("Exit code 137");
    await expect(lastCrash).toContainText("not restarted: crash loop");
    await expect(page.locator("[data-console-detached]")).toContainText(
      "Commands cannot reach the server until the node reattaches.",
    );
    // Review L4: commands cannot reach a detached server, so the input says why.
    await expect(page.getByLabel("Console command")).toBeDisabled();
    await expect(
      page.getByText("Commands cannot be sent while the console output is paused."),
    ).toBeVisible();
  });

  // AC: SPEC-0014 AC-10
  test("live meters show the newest value and the peak in the instance's decimal units", async ({
    page,
  }) => {
    await page.goto(`${LOBBY}?${MOCK}`);
    const charts = page.locator("[data-live-charts]");
    await expect(charts.getByRole("heading", { name: "Live usage" })).toBeVisible();
    // D57: three stats frames; the account follows app.units = decimal (D40).
    // TASK-0342: one meter row per resource, the newest value and (for screen
    // readers, with a tick on the bar) the period's peak.
    const memory = charts.locator('[data-usage-value="memory"]');
    await expect(memory).toContainText("1.5 GB");
    await expect(memory).toContainText("peak 1.5 GB");
    await expect(charts.locator('[data-usage-value="cpu"]')).toContainText("peak 135%");
    // Network rates come from the cumulative counters: 2.5 MB in 10 s.
    await expect(charts.locator('[data-usage="network"]')).toContainText("250 kB/s");
    await expect(charts).toContainText("Last 5 minutes");
    // D40: the instance's units are applied before the first render, so the
    // other sizes of the page use them too (not only the charts). The limits
    // sit in the "Diagnostics" disclosure.
    await page.getByText("Diagnostics", { exact: true }).click();
    await expect(page.getByText("Disk limit").locator("..")).toContainText("GB");
    // Every meter bar is decorative; the text next to it is its alternative.
    for (const bar of await charts.locator("[data-meter]").all()) {
      await expect(bar).toHaveAttribute("aria-hidden", "true");
    }
  });

  // AC: SPEC-0014 AC-10
  test("the chart lines do not animate under reduced motion", async ({ page }) => {
    await page.emulateMedia({ reducedMotion: "reduce" });
    await page.goto(`${LOBBY}?${MOCK}`);
    // TASK-0433: the history mounts behind the "History (24 h)" disclosure.
    await page.getByText("History (24 h)").click();
    const line = page.locator("[data-usage-history] polyline").first();
    await expect(line).toBeAttached();
    const running = await line.evaluate((element) => element.getAnimations().length);
    expect(running).toBe(0);
  });

  // AC: SPEC-0014 AC-10
  test("an outdated node shows the warning and the SPEC-0003 file manager only", async ({
    page,
  }) => {
    await page.goto(`${SURVIVAL}?${MOCK}`);
    await expect(page.locator("[data-node-outdated]")).toContainText(
      "Node outdated: denylist, crash policy and IO weight are not applied",
    );
    await page.goto(`${SURVIVAL}/files?path=.&${MOCK}`);
    await expect(page.getByRole("table")).toBeVisible();
    await expect(page.getByRole("button", { name: "Download from URL" })).toHaveCount(0);
    await expect(page.getByRole("search", { name: "Search file names" })).toHaveCount(0);
    // Downloads fall back to the plain downloadFile form (D56).
    const posted: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "POST") posted.push(new URL(request.url()).pathname);
    });
    const download = page.waitForEvent("download");
    await rowAction(page, "server.properties", "Download");
    await download;
    expect(posted.some((path) => path.endsWith("/fs/download"))).toBe(true);
    expect(posted.some((path) => path.endsWith("/fs/download-sessions"))).toBe(false);
  });
});

test.describe("file manager remainder", () => {
  // AC: SPEC-0014 AC-10
  test("search marks a truncated result and links the matches", async ({ page }) => {
    await openFiles(page);
    const search = page.getByRole("search", { name: "Search file names" });
    const box = search.getByRole("searchbox");
    await box.focus();
    await page.keyboard.type("co");
    await page.keyboard.press("Enter");
    await expect(search.getByText("Enter at least 3 characters.")).toBeVisible();
    await box.fill("");
    await page.keyboard.type("config");
    await page.keyboard.press("Enter");
    const results = page.locator("[data-search-results]");
    const heading = results.getByRole("heading", { name: '1 match for "config"' });
    await expect(heading).toBeFocused();
    await expect(results.getByRole("link", { name: "config.yml" })).toBeVisible();
    await expect(results.locator("[data-search-truncated]")).toHaveCount(0);
    // A glob stands in for a search that hit a bound in the mock (D11).
    await box.fill("*.txt");
    await page.keyboard.press("Enter");
    await expect(results.locator("[data-search-truncated]")).toContainText(
      "The search stopped early",
    );
    // The denied "logs" folder is never in the results (D15).
    await box.fill("latest");
    await page.keyboard.press("Enter");
    await expect(results.getByRole("heading", { name: 'No names match "latest"' })).toBeVisible();
  });

  // AC: SPEC-0014 AC-10
  test("copy makes '<name> copy<.ext>' next to the source", async ({ page }) => {
    await openFiles(page);
    await rowAction(page, "ops.json", "Make a copy");
    await expect(page.getByText("Copied ops.json to ops copy.json.")).toBeVisible();
    await expect(page.getByRole("link", { name: "ops copy.json" })).toBeVisible();
    await rowAction(page, "ops.json", "Make a copy");
    await expect(page.getByText("Copied ops.json to ops copy 2.json.")).toBeVisible();
  });

  // AC: SPEC-0014 AC-10
  test("pull from a URL: checks, refusals, progress and the new file", async ({ page }) => {
    await openFiles(page);
    await openUploadItem(page, "Upload", "From a URL");
    const dialog = page.getByRole("dialog", { name: "Download a file from a URL" });
    await expect(dialog).toBeVisible();
    const url = dialog.getByLabel("File address (URL)");
    await expect(url).toBeFocused();
    await page.keyboard.type("ftp://example.com/plugin.jar");
    await page.keyboard.press("Enter");
    await expect(dialog.getByText("Only https addresses can be used.")).toBeVisible();
    await expect(url).toBeFocused();
    await url.fill("https://192.168.1.10/plugin.jar");
    await page.keyboard.press("Enter");
    await expect(dialog.getByRole("alert")).toHaveText(
      "Files cannot be downloaded from this address. Use a public address.",
    );
    await url.fill("https://example.com/plugins/worldedit.jar");
    await page.keyboard.press("Enter");
    await expect(dialog).toBeHidden();
    const operations = page.getByRole("region", { name: "File operations" });
    await expect(operations.getByText("Download from URL: Done")).toBeVisible({ timeout: 15_000 });
    await expect(operations.getByText("worldedit.jar")).toBeVisible();
    await expect(page.getByRole("link", { name: "worldedit.jar" })).toBeVisible();
  });

  // AC: SPEC-0014 AC-10
  test("the pull dialog closes with Escape and returns focus", async ({ page }) => {
    await openFiles(page);
    const opener = page.getByRole("button", { name: "Upload", exact: true });
    await openUploadItem(page, "Upload", "From a URL");
    await expect(page.getByRole("dialog")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog")).toBeHidden();
    await expect(opener).toBeFocused();
  });

  // AC: SPEC-0014 AC-10
  test("resumable and archive downloads post the token in a top-level form only", async ({
    page,
  }) => {
    const posted: { path: string; body: string }[] = [];
    page.on("request", (request) => {
      if (request.method() === "POST" && /\/fs\/download/.test(request.url())) {
        posted.push({ path: new URL(request.url()).pathname, body: request.postData() ?? "" });
      }
    });
    await openFiles(page);
    await expect(page.locator("[data-download-hint]")).toContainText("for 10 minutes");

    const single = page.waitForEvent("download");
    await rowAction(page, "server.properties", "Download");
    expect((await single).suggestedFilename()).toBe("server.properties");
    const session = posted.find((entry) => entry.path.endsWith("/fs/download-sessions"));
    expect(session).toBeDefined();
    const sessionForm = new URLSearchParams(session?.body);
    expect([...sessionForm.keys()]).toEqual(["token", "path"]);
    expect(sessionForm.get("path")).toBe("server.properties");

    await page.getByRole("checkbox", { name: "Select plugins" }).focus();
    await page.keyboard.press("Space");
    await page.getByRole("checkbox", { name: "Select ops.json" }).focus();
    await page.keyboard.press("Space");
    const archive = page.waitForEvent("download");
    await pressButton(page, "Download as archive");
    expect((await archive).suggestedFilename()).toBe("server.tar.gz");
    const archivePost = posted.find((entry) => entry.path.endsWith("/fs/download-archive"));
    const archiveForm = new URLSearchParams(archivePost?.body);
    expect([...archiveForm.keys()]).toEqual(["token", "root", "paths", "paths"]);
    expect(archiveForm.getAll("paths")).toEqual(["plugins", "ops.json"]);
    // Never a token in a URL, the page or a leftover form.
    for (const entry of posted) expect(entry.path).not.toContain("EXAMPLE");
    expect(page.url()).not.toContain("EXAMPLE");
    await expect(page.locator("form[action*='/fs/download']")).toHaveCount(0);
    expect(await page.content()).not.toContain("EXAMPLE.mock-files");
  });

  // AC: SPEC-0014 AC-10
  test("downloads stay top-level form POSTs from the node's origin, never a frame", async ({
    page,
  }) => {
    // rv0137 H1: the File API on another origin (127.0.0.1) under the
    // panel-like CSP, which allows node origins in connect-src and
    // form-action only. A frame would be blocked there.
    const violations = await recordCspViolations(page);
    const navigations: { url: string; main: boolean; body: string }[] = [];
    await page.route(
      /^http:\/\/127\.0\.0\.1:\d+\/api\/servers\/.*\/fs\/download-(archive|sessions)$/,
      async (route) => {
        const request = route.request();
        navigations.push({
          url: request.url(),
          main: request.frame() === page.mainFrame() && request.isNavigationRequest(),
          body: request.postData() ?? "",
        });
        const archive = request.url().endsWith("/download-archive");
        await route.fulfill({
          status: 200,
          headers: {
            "Content-Type": archive ? "application/gzip" : "application/octet-stream",
            "Content-Disposition": `attachment; filename="${archive ? "server.tar.gz" : "server.properties"}"`,
          },
          body: "mock",
        });
      },
    );
    await page.goto(`${LOBBY}/files?path=.&mock=parity-remote`);
    await expect(page.getByRole("table")).toBeVisible();

    const single = page.waitForEvent("download");
    await rowAction(page, "server.properties", "Download");
    expect((await single).suggestedFilename()).toBe("server.properties");

    await page.getByRole("checkbox", { name: "Select plugins" }).focus();
    await page.keyboard.press("Space");
    const archive = page.waitForEvent("download");
    await pressButton(page, "Download as archive");
    expect((await archive).suggestedFilename()).toBe("server.tar.gz");

    expect(navigations.map((entry) => new URL(entry.url).pathname.split("/").pop())).toEqual([
      "download-sessions",
      "download-archive",
    ]);
    for (const entry of navigations) {
      expect(new URL(entry.url).hostname).toBe("127.0.0.1");
      // The main frame navigates: no frame, no form target (D61, the CSP).
      expect(entry.main).toBe(true);
      expect(new URLSearchParams(entry.body).has("token")).toBe(true);
    }
    await expect(page.locator("iframe")).toHaveCount(0);
    expect(new URL(page.url()).pathname).toBe(`${LOBBY}/files`);
    expect(unexpectedCspViolations(await violations())).toEqual([]);
  });

  // AC: SPEC-0014 AC-10
  test("a folder the egg denies shows file_denied without a retry", async ({ page }) => {
    await page.goto(`${LOBBY}/files?path=logs&${MOCK}`);
    const denied = page.locator("[data-file-denied]");
    await expect(denied).toContainText("The egg of this server blocks access to this folder");
    await expect(denied.getByRole("button", { name: "Try again" })).toHaveCount(0);
    await page.goto(`${LOBBY}/files/edit?path=logs%2Flatest.log&${MOCK}`);
    await expect(page.locator("[data-file-denied]")).toContainText(
      "The egg of this server blocks access to this file",
    );
  });
});

test.describe("admin server page", () => {
  // AC: SPEC-0014 AC-10
  test("install output streams as text and the full log downloads", async ({ page }) => {
    await page.goto(`${LOBBY_ADMIN}?${MOCK}`);
    const section = page.locator("[data-install-output]");
    await expect(section.getByRole("heading", { name: "Full install output" })).toBeVisible();
    const follow = section.getByRole("button", { name: "Follow the install output" });
    await follow.focus();
    await page.keyboard.press("Enter");
    await expect(section.getByRole("status").first()).toHaveText("The last install succeeded.");
    const terminal = section.getByRole("region", { name: "Install output" });
    await expect(terminal).toContainText("RCON_PASSWORD=[redacted]");
    // Negative case 1: console text is never rendered as HTML.
    await expect(terminal).toContainText("<b>this is text, not HTML</b>");
    await expect(page.locator("b", { hasText: "this is text, not HTML" })).toHaveCount(0);

    const download = page.waitForEvent("download");
    await section.getByRole("button", { name: "Download the full log" }).focus();
    await page.keyboard.press("Enter");
    expect((await download).suggestedFilename()).toMatch(/^install-.*\.log$/);
  });

  // AC: SPEC-0014 AC-10
  test("crash policy and IO weight save with their state", async ({ page }) => {
    await page.goto(`${LOBBY_ADMIN}?tab=startup&${MOCK}`);
    const policy = page.locator("[data-crash-policy]");
    const restart = policy.getByRole("checkbox", { name: /Restart the server after a crash/ });
    await expect(restart).toBeChecked();
    await restart.focus();
    await page.keyboard.press("Space");
    await pressButton(page, "Save crash policy");
    await expect(policy.getByRole("status")).toHaveText("Crash policy saved.");

    const weight = page.locator("[data-io-weight]");
    await expect(weight).toContainText("IO weight not supported on this node");
    const input = weight.getByLabel("IO weight (10–1000, default 500)");
    await input.fill("5");
    await input.press("Enter");
    await expect(weight.getByText("Enter a whole number from 10 to 1000.")).toBeVisible();
    await expect(input).toBeFocused();
    await input.fill("800");
    await input.press("Enter");
    await expect(weight.getByRole("status")).toHaveText(
      "IO weight saved. It applies at the next start of the server.",
    );
  });
});

test.describe("nodes", () => {
  // AC: SPEC-0014 AC-10
  test("tags, orphan containers, locked settings and node charts", async ({ page }) => {
    await page.goto(`${NODE}?${MOCK}`);
    // TASK-0640: unknown containers show on the overview, the runtime report in its technical details.
    await page.getByText("Show the containers").click();
    await expect(page.locator("[data-orphans]").getByRole("table")).toContainText(
      "halvo-srv_01jd0000000000000000000099",
    );
    await page.locator("[data-node-details] summary").click();
    await expect(page.getByText("Turned off on the node (--no-remote-settings)")).toBeVisible();
    await expect(page.getByText("No: IO weight not supported on this node")).toBeVisible();
    await page.getByRole("tab", { name: "Settings" }).click();
    // D59: the locked fields are read-only and say why.
    await expect(page.locator('[data-locked-field="memory_reserve_mib"]')).toBeVisible();
    await expect(page.locator('input[name="memory_reserve_mib"]')).toHaveAttribute("readonly", "");
    // D57: the curves show the panel's hour of samples (TASK-0640: no longer the
    // account's 5 minutes), so the 390 % outlier 58 minutes ago belongs to the
    // range, the range names its hour, and the axis ends at the node's limit.
    await page.getByRole("tab", { name: "Overview" }).click();
    const cpu = page.locator('[data-usage="cpu"]');
    await expect(cpu).toContainText("to 3.9 in the last hour");
    await expect(cpu).toContainText("100%");
    await expect(cpu).not.toContainText("390");
    await expect(page.locator('[data-usage="memory"]')).toContainText("in the last hour");
    await page.getByRole("tab", { name: "Settings" }).click();
    // Review M2: a locked backup limit is read-only with the same note.
    await expect(page.locator('input[name="backup_upload_limit_kib"]')).toHaveAttribute(
      "readonly",
      "",
    );
    await expect(page.locator('[data-locked-field="backup_upload_limit_kib"]')).toBeVisible();

    const form = page.locator("[data-node-tags]");
    const tags = form.getByLabel("Tags (separated by commas)");
    await expect(tags).toHaveValue("eu-central, nvme");
    await tags.fill("eu-central, Bad Tag");
    await tags.press("Enter");
    await expect(form.getByText('"Bad" is not a valid tag.', { exact: false })).toBeVisible();
    await expect(tags).toBeFocused();
    await tags.fill("eu-central, nvme, gpu");
    await tags.press("Enter");
    await expect(form.getByRole("status")).toHaveText("Tags saved.");
  });

  // AC: SPEC-0014 AC-10
  test("the node list filters by tags (AND)", async ({ page }) => {
    await page.goto(`/admin/nodes?${MOCK}`);
    const filter = page.getByRole("search", { name: "Filter nodes by tags" });
    const box = filter.getByLabel("Show only nodes with all of these tags");
    await box.focus();
    await page.keyboard.type("eu-central, nvme");
    await page.keyboard.press("Enter");
    const list = page.getByRole("region", { name: "All nodes" });
    await expect(list.getByRole("link", { name: "node-1" })).toBeVisible();
    await expect(list.getByRole("link", { name: /Rechenzentrum-Frankfurt/ })).toHaveCount(0);
    // Review L3: an empty filter result is not "no nodes yet".
    await box.fill("nowhere");
    await box.press("Enter");
    await expect(page.locator("[data-tag-filter-empty]")).toContainText(
      "No node carries all of these tags.",
    );
    await pressButton(page, "Reset filters");
    await expect(list.getByRole("link", { name: /Rechenzentrum-Frankfurt/ })).toBeVisible();
  });
});

// AC: SPEC-0014 AC-10
test("the egg page asks to re-import for dropped ini/xml/toml files", async ({ page }) => {
  await page.goto(`${PAPER_EGG}?${MOCK}`);
  const warning = page.locator("[data-egg-reimport]");
  await expect(warning).toContainText("Re-import to restore the ini/xml/toml config files");
  await expect(warning.getByRole("link", { name: "Import the egg again" })).toBeVisible();
});

// AC: SPEC-0014 AC-10
test("auto-deploy lists the reasons per node, then places the server", async ({ page }) => {
  await page.goto(`/admin/servers/new?${MOCK}`);
  await page.getByLabel("Name", { exact: true }).fill("Deployed");
  const automatic = page.getByRole("radio", { name: "Automatically on a node with matching tags" });
  await automatic.focus();
  await page.keyboard.press("Space");
  await expect(automatic).toBeChecked();
  await expect(page.getByLabel("Node", { exact: true })).toHaveCount(0);
  const tags = page.getByLabel("Node tags (separated by commas)");
  await tags.fill("gpu");
  await pressButton(page, "Create server");
  const reasons = page.locator("[data-deploy-rejections]");
  await expect(reasons).toContainText("No node can take the server");
  await expect(reasons).toContainText("node-1: not enough free memory");
  await expect(tags).toBeFocused();
  await tags.fill("eu-central");
  await pressButton(page, "Create server");
  await expect(page).toHaveURL(/\/servers\/srv_/);
});

interface State {
  name: string;
  open: (page: Page) => Promise<void>;
}

const states: State[] = [
  {
    name: "server page with crash loop, detached console and charts",
    open: async (page) => {
      await page.goto(`${LOBBY}?${MOCK}`);
      await expect(page.locator('[data-usage-value="memory"]')).toBeVisible();
    },
  },
  {
    name: "files with search results and the pull dialog",
    open: async (page) => {
      await openFiles(page);
      const box = page.getByRole("search", { name: "Search file names" }).getByRole("searchbox");
      await box.fill("*.txt");
      await box.press("Enter");
      await expect(page.locator("[data-search-truncated]")).toBeVisible();
      await openUploadItem(page, "Upload", "From a URL");
      await expect(page.getByRole("dialog")).toBeVisible();
    },
  },
  {
    name: "admin server page with install output and runtime policy",
    open: async (page) => {
      await page.goto(`${LOBBY_ADMIN}?${MOCK}`);
      await pressButton(page, "Follow the install output");
      await expect(page.getByText("The last install succeeded.")).toBeVisible();
    },
  },
  {
    name: "node page with tags, runtime report and charts",
    open: async (page) => {
      await page.goto(`${NODE}?${MOCK}`);
      await expect(page.locator('[data-usage="cpu"] svg').first()).toBeVisible();
    },
  },
  {
    name: "create server with the deploy reasons",
    open: async (page) => {
      await page.goto(`/admin/servers/new?${MOCK}`);
      await page.getByLabel("Name", { exact: true }).fill("Deployed");
      await page.getByRole("radio", { name: "Automatically on a node with matching tags" }).check();
      await page.getByLabel("Node tags (separated by commas)").fill("gpu");
      await pressButton(page, "Create server");
      await expect(page.locator("[data-deploy-rejections]")).toBeVisible();
    },
  },
];

for (const colorScheme of ["light", "dark"] as const) {
  for (const state of states) {
    // AC: SPEC-0014 AC-10
    test(`axe: ${state.name} (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await state.open(page);
      await expectNoAxeViolations(page);
    });
  }
}

test.describe("reflow at 320 CSS px with long German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });
  const german: State[] = [
    {
      name: "server page",
      open: async (page) => {
        await page.goto(`${LOBBY}?${MOCK}`);
        await expect(page.locator("[data-crash-loop]")).toContainText("Absturzschleife");
        await expect(page.locator('[data-usage-value="memory"]')).toContainText("GB");
      },
    },
    {
      name: "outdated node warning",
      open: async (page) => {
        await page.goto(`${SURVIVAL}?${MOCK}`);
        await expect(page.locator("[data-node-outdated]")).toContainText(
          "Knoten veraltet: Sperrliste, Absturzrichtlinie und IO-Gewicht werden nicht angewendet.",
        );
      },
    },
    {
      name: "pull dialog",
      open: async (page) => {
        await openFiles(page);
        await openUploadItem(page, "Hochladen", "Von URL herunterladen");
        await expect(page.getByRole("dialog")).toBeVisible();
      },
    },
    {
      name: "node page",
      open: async (page) => {
        await page.goto(`${NODE}?${MOCK}`);
        await page.getByText("Container anzeigen").click();
        await expect(page.locator("[data-orphans]").getByRole("table")).toBeVisible();
        await page.locator("[data-node-details] summary").click();
        await expect(page.getByRole("region", { name: "Laufzeitbericht" })).toBeVisible();
      },
    },
    {
      name: "admin server page",
      open: async (page) => {
        await page.goto(`${LOBBY_ADMIN}?tab=startup&${MOCK}`);
        await expect(page.getByText("Absturzbehandlung und IO-Gewicht")).toBeVisible();
      },
    },
  ];
  for (const state of german) {
    // AC: SPEC-0014 AC-10
    test(`320 px German: ${state.name}`, async ({ page }) => {
      await state.open(page);
      await expectNoHorizontalScroll(page);
      await expectNoTruncation(page);
    });
  }
});
