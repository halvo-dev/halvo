// TASK-0322 (Jonas, 2026-12-01), Alpenglow: the server header (way back, name
// as the h1, state, address, power), the tab bar below it, then the usage
// tiles and the console down to the bottom of the viewport with a
// resize edge (pointer and keys, stored per browser), the node trust hint
// above the console without pushing it out of view at 1280x800, and the SFTP
// connection and the server ID in Settings > About this server. Axe in both
// colour schemes, no CSP violation, no sideways scroll at 390 px.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { recordCspViolations, unexpectedCspViolations } from "./helpers";

const SERVER = "/servers/srv_01jd0000000000000000000001";
const OVERVIEW = `${SERVER}?mock=servers`;
const SETTINGS = `${SERVER}/settings?mock=servers`;
const NODE = "https://node-1.example.com:8443";

async function openOverview(page: Page, path = OVERVIEW) {
  await page.goto(path);
  await expect(page.getByRole("heading", { level: 2, name: "Console" })).toBeVisible();
  await expect(page.locator("[data-console-box]")).toBeVisible();
}

/** The console box's bottom plus what sits under it in its section. */
async function consoleBottom(page: Page): Promise<number> {
  return page.evaluate(() => {
    const box = document.querySelector("[data-console-box]");
    const section = box?.closest("section");
    if (!(box instanceof HTMLElement) || !(section instanceof HTMLElement)) return -1;
    return section.getBoundingClientRect().bottom;
  });
}

for (const viewport of [
  { width: 1440, height: 900 },
  { width: 1280, height: 800 },
]) {
  test.describe(`${viewport.width}x${viewport.height}`, () => {
    test.use({ viewport });

    // Task: TASK-0322 AC-01
    // Task: TASK-0322 AC-02
    test("header h1, tabs, tiles, then the console down to the viewport bottom", async ({
      page,
    }) => {
      const violations = await recordCspViolations(page);
      await openOverview(page);
      const heading = page.getByRole("heading", { level: 1 });
      await expect(heading).toHaveCount(1);
      await expect(heading).toHaveText("Lobby");
      await expect(
        page
          .getByRole("navigation", { name: "Breadcrumb" })
          .getByRole("link", { name: "Back to servers" }),
      ).toHaveAttribute("href", "/servers");
      await expect(page).toHaveTitle(/^Lobby · /);
      const tabs = page.getByRole("navigation", { name: "Server sections" });
      const tabsBox = await tabs.boundingBox();
      const consoleBox = await page.locator("[data-console-box]").boundingBox();
      expect(tabsBox).not.toBeNull();
      expect(consoleBox).not.toBeNull();
      if (tabsBox === null || consoleBox === null) return;
      // The tiles follow the tab bar with one section gap, the console follows
      // them with the history line at most in between.
      const meters = await page.locator("[data-live-charts]").boundingBox();
      expect(meters).not.toBeNull();
      if (meters === null) return;
      expect(meters.y - (tabsBox.y + tabsBox.height)).toBeLessThanOrEqual(28);
      expect(consoleBox.y).toBeGreaterThan(meters.y + meters.height - 1);
      expect(consoleBox.y - (meters.y + meters.height)).toBeLessThanOrEqual(80);
      // Its section ends one bottom padding above the viewport's bottom.
      const bottom = await consoleBottom(page);
      expect(Math.abs(viewport.height - 24 - bottom)).toBeLessThanOrEqual(2);
      expect(unexpectedCspViolations(await violations())).toEqual([]);
    });
  });
}

test.describe("resize edge", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  // Task: TASK-0322 AC-02
  test("keys and pointer resize the console, the height survives a reload", async ({ page }) => {
    await openOverview(page);
    const edge = page.getByRole("separator", { name: "Console height" });
    const box = page.locator("[data-console-box]");
    // TASK-0333: the fitted height leaves room for what sits under the box; the
    // command history hint joins it once the console connects (28 px). Measure
    // after that, and read the value and the box in one go.
    await expect(page.getByRole("textbox", { name: "Console command" })).toBeEnabled();
    await expect(
      page.getByText("Use the up and down arrow keys to go through previous commands."),
    ).toBeVisible();
    const measure = () =>
      box.evaluate((element) => ({
        value: Number(
          document.querySelector("[data-console-resize]")?.getAttribute("aria-valuenow"),
        ),
        height: element.getBoundingClientRect().height,
      }));
    await expect
      .poll(async () => {
        const { value, height } = await measure();
        return Math.abs(value - height);
      })
      .toBeLessThan(0.5);
    const fitted = (await measure()).value;

    // Keyboard: Tab reaches the edge after the command field.
    await page.getByRole("textbox", { name: "Console command" }).focus();
    await page.keyboard.press("Tab");
    await page.keyboard.press("Tab");
    await expect(edge).toBeFocused();
    await page.keyboard.press("ArrowDown");
    await page.keyboard.press("ArrowDown");
    await expect(edge).toHaveAttribute("aria-valuenow", String(fitted + 80));
    expect((await box.boundingBox())?.height).toBeCloseTo(fitted + 80, 0);
    await page.keyboard.press("Home");
    await expect(edge).toHaveAttribute("aria-valuenow", "320");

    // Pointer: drag the edge 200 px down, taller than the viewport allows.
    const handle = await edge.boundingBox();
    expect(handle).not.toBeNull();
    if (handle === null) return;
    const x = handle.x + handle.width / 2;
    const y = handle.y + handle.height / 2;
    await page.mouse.move(x, y);
    await page.mouse.down();
    await page.mouse.move(x, y + 100, { steps: 4 });
    await page.mouse.move(x, y + 200, { steps: 4 });
    await page.mouse.up();
    await expect(edge).toHaveAttribute("aria-valuenow", "520");

    // Stored per browser.
    await page.reload();
    await expect(page.getByRole("separator", { name: "Console height" })).toHaveAttribute(
      "aria-valuenow",
      "520",
    );
    // A double click fits the window again and forgets the choice.
    await page.getByRole("separator", { name: "Console height" }).dblclick();
    await expect(page.getByRole("separator", { name: "Console height" })).toHaveAttribute(
      "aria-valuenow",
      String(fitted),
    );
    expect(await page.evaluate(() => localStorage.getItem("halvo.console.height"))).toBeNull();
  });
});

/**
 * The console socket goes to an HTTPS node the browser does not trust: the
 * token's socket URL points at NODE and the node's probe fails like an
 * untrusted certificate (fetch rejects with a TypeError).
 */
async function untrustedConsoleNode(page: Page): Promise<void> {
  await page.addInitScript((node) => {
    const original = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const url = input instanceof Request ? input.url : String(input);
      if (url.startsWith(node)) throw new TypeError("Load failed");
      const response = await original(input, init);
      if (!/\/console-token$/.test(new URL(url, location.href).pathname) || !response.ok) {
        return response;
      }
      const token = (await response.json()) as { socket_url: string };
      token.socket_url = token.socket_url.replace(/^wss?:\/\/[^/]+/, node.replace("https", "wss"));
      return new Response(JSON.stringify(token), {
        status: response.status,
        headers: response.headers,
      });
    };
  }, NODE);
}

/**
 * A socket to NODE closes before it opens, as one to an untrusted certificate
 * does. Installed after the mock worker started (it wraps WebSocket at boot
 * and reports every unhandled socket as open), so the page must navigate on
 * the client afterwards.
 */
async function failNodeSockets(page: Page): Promise<void> {
  await page.evaluate((node) => {
    const host = new URL(node).host;
    const Patched = window.WebSocket;
    class FailingSocket extends EventTarget {
      readyState = 0;
      onopen: ((event: Event) => void) | null = null;
      onclose: ((event: CloseEvent) => void) | null = null;
      onerror: ((event: Event) => void) | null = null;
      onmessage: ((event: MessageEvent) => void) | null = null;
      constructor(readonly url: string) {
        super();
        setTimeout(() => {
          this.readyState = 3;
          this.onerror?.(new Event("error"));
          this.onclose?.(new CloseEvent("close", { code: 1006 }));
        }, 50);
      }
      send() {}
      close() {}
    }
    window.WebSocket = new Proxy(Patched, {
      construct(target, args: [string | URL, ...unknown[]]) {
        return String(args[0]).includes(host)
          ? (new FailingSocket(String(args[0])) as unknown as WebSocket)
          : Reflect.construct(target, args);
      },
    });
  }, NODE);
}

test.describe("node trust hint", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  // Task: TASK-0322 AC-05
  test("sits above the console and keeps it in view at 1280x800", async ({ page }) => {
    await untrustedConsoleNode(page);
    await page.goto("/servers?mock=servers");
    const lobby = page.getByRole("link", { name: "Lobby" }).first();
    await expect(lobby).toBeVisible();
    await failNodeSockets(page);
    await lobby.click();
    const hint = page.locator("[data-node-trust-hint]");
    await expect(hint).toBeVisible({ timeout: 20_000 });
    await waitForAnimations(page);
    const hintBox = await hint.boundingBox();
    const consoleBox = await page.locator("[data-console-box]").boundingBox();
    expect(hintBox).not.toBeNull();
    expect(consoleBox).not.toBeNull();
    if (hintBox === null || consoleBox === null) return;
    expect(consoleBox.y).toBeGreaterThan(hintBox.y + hintBox.height - 1);
    // The console's header, output and command field stay above the fold.
    expect(consoleBox.y + consoleBox.height).toBeLessThanOrEqual(800);
    expect(consoleBox.height).toBeGreaterThanOrEqual(320);
    // Not connected: the reason stands in the command field's place.
    await expect(page.getByRole("textbox", { name: "Console command" })).toBeDisabled();
    await expect(
      page.getByText("Commands can be sent once the console is connected."),
    ).toBeInViewport();
    await expectNoAxeViolations(page);
    await page.screenshot({ path: "test-results/TASK-0322-trust-1280x800.png" });
  });
});

test.describe("About this server", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  // Task: TASK-0322 AC-03
  // Task: TASK-0322 AC-04
  test("shows the SFTP connection and the server ID with copy", async ({ page }) => {
    await page.goto(SETTINGS);
    const about = page.getByRole("region", { name: "About this server" });
    await expect(about).toBeVisible();
    const sftp = about.getByRole("region", { name: "SFTP" });
    for (const name of [
      "Copy the SFTP address",
      "Copy the SFTP host",
      "Copy the SFTP port",
      "Copy username",
    ]) {
      await expect(sftp.getByRole("button", { name })).toBeVisible();
    }
    await expect(sftp.getByRole("link", { name: "Change password" })).toHaveAttribute(
      "href",
      "/account",
    );
    await expect(about.getByRole("button", { name: "Copy the server ID" })).toBeVisible();
    await expect(about.getByText("Technical details")).toHaveCount(0);
  });
});

for (const scheme of ["dark", "light"] as const) {
  // Task: TASK-0322 AC-01
  // Task: TASK-0322 AC-02
  // Task: TASK-0322 AC-03
  test(`axe: overview and settings (${scheme})`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: scheme });
    await page.setViewportSize({ width: 1280, height: 800 });
    await openOverview(page);
    await waitForAnimations(page);
    await expectNoAxeViolations(page);
    await page.goto(SETTINGS);
    await expect(page.getByRole("region", { name: "SFTP" })).toBeVisible();
    await waitForAnimations(page);
    await expectNoAxeViolations(page);
  });
}

test.describe("phone", () => {
  test.use({ viewport: { width: 390, height: 844 } });

  // Task: TASK-0322 AC-01
  // Task: TASK-0322 AC-02
  test("no sideways scroll; the console is tall enough to read", async ({ page }) => {
    await openOverview(page);
    await expectNoHorizontalScroll(page);
    const edge = page.getByRole("separator", { name: "Console height" });
    expect(Number(await edge.getAttribute("aria-valuenow"))).toBeGreaterThanOrEqual(320);
    await page.goto(SETTINGS);
    await expect(page.getByRole("region", { name: "SFTP" })).toBeVisible();
    await expectNoHorizontalScroll(page);
  });
});
