// TASK-0704: the dialog for the name and the address of a node in the mock build:
// the keyboard alone through sudo, a warning and the second confirmation, then
// every state in German at 320 CSS px and with axe in both colour schemes. The
// host of an address picks the mock's answer (src/mocks/admin-node-identity.ts).
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { MOCK_PASSWORD } from "./helpers";

const NODE = "/admin/nodes/node_01jd0000000000000000000001?tab=settings";
const PAGE = `${NODE}&mock=servers`;
const LONG_NAME = "Rechenzentrumsinfrastrukturknoten-Falkenstein-Nord-0123456789-ab";
const LONG_HOST = `${"rechenzentrumsinfrastruktur-falkenstein.".repeat(4)}example.net:28443`;

const row = (page: Page) => page.locator("[data-node-identity]");
const dialog = (page: Page) => page.locator("[data-node-identity-dialog]");

async function confirmSudo(page: Page) {
  const password = page.locator("input[type=password]");
  await expect(password).toBeFocused();
  await page.keyboard.insertText(MOCK_PASSWORD);
  await page.keyboard.press("Enter");
  await expect(password).toBeHidden();
}

/** Replaces the text of the focused field, as a person would with the keyboard. */
async function retype(page: Page, text: string) {
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.insertText(text);
}

async function open(page: Page, path = PAGE) {
  await page.goto(path);
  await row(page).getByRole("button").focus();
  await page.keyboard.press("Enter");
  await expect(dialog(page).getByLabel("Name", { exact: true })).toBeFocused();
}

/** From the open dialog to the answer about `address`, through sudo. */
async function check(page: Page, address: string) {
  await page.keyboard.press("Tab");
  await retype(page, address);
  await page.keyboard.press("Enter");
  await confirmSudo(page);
}

test.describe("keyboard", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  // Task: TASK-0704 AC-04
  test("changes name and address through sudo, a warning and a confirmation", async ({ page }) => {
    await open(page);
    await retype(page, "fsn-1");
    await check(page, "https://cdn.example.net");
    const warning = dialog(page).getByRole("group", {
      name: "Another certificate answers at this address",
    });
    await expect(warning).toBeFocused();
    await expect(warning).toHaveAccessibleDescription(/another machine answers at cdn\.example/);
    // Enter on the warning does nothing; the confirmation is a step of its own.
    await page.keyboard.press("Enter");
    await expect(warning).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(dialog(page).getByRole("button", { name: "Cancel" })).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(dialog(page).getByRole("button", { name: "Save anyway" })).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(
      dialog(page).getByRole("heading", { name: "The address was changed" }),
    ).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(dialog(page)).toBeHidden();
    await expect(row(page).getByRole("button")).toBeFocused();
    await expect(row(page)).toContainText("https://cdn.example.net");
    await expect(page.getByRole("heading", { level: 1 })).toHaveText("fsn-1");
    // Without a scenario in the URL the mock keeps what was saved.
    await page.goto(NODE);
    await expect(row(page)).toContainText("https://cdn.example.net");
  });

  // Task: TASK-0704 AC-01
  test("a taken name and an address in use show at their fields", async ({ page }) => {
    await open(page);
    const other = await page.evaluate(async () => {
      const list = (await (await fetch("/api/application/nodes")).json()) as {
        data: { id: string; name: string; public_url: string }[];
      };
      return list.data.find((node) => node.id !== "node_01jd0000000000000000000001");
    });
    if (other === undefined) throw new Error("the scenario has one node only");
    const own = await dialog(page).getByLabel("Name", { exact: true }).inputValue();
    await retype(page, other.name);
    await page.keyboard.press("Enter");
    const name = dialog(page).getByLabel("Name", { exact: true });
    await expect(name).toHaveAccessibleDescription("A node with this name already exists.");
    await expect(name).toBeFocused();
    await retype(page, own);
    await check(page, other.public_url);
    const address = dialog(page).getByLabel("Address", { exact: true });
    await expect(address).toHaveAccessibleDescription(/Another node already has this address\.$/);
    await expect(address).toBeFocused();
  });

  // Task: TASK-0704 AC-02
  test("sudo cancelled: the dialog closes and can be opened again", async ({ page }) => {
    await open(page);
    await page.keyboard.press("Tab");
    await retype(page, "https://fsn-1.example.net");
    await page.keyboard.press("Enter");
    await expect(page.locator("input[type=password]")).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog")).toHaveCount(0);
    await expect(row(page).getByRole("button")).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(dialog(page).getByLabel("Address", { exact: true })).toHaveValue(
      "https://node-1.example.com:8443",
    );
  });
});

/**
 * The tokens lead to a node at another origin. The preview's policy does not
 * name it, like that of a page from before the change of the address.
 */
async function moveTheNode(page: Page) {
  await page.addInitScript(() => {
    const original = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const response = await original(input, init);
      const url = input instanceof Request ? input.url : String(input);
      if (!/\/(files|console)-token$/.test(url) || !response.ok) return response;
      const text = (await response.text()).replace(
        /(http|ws)s?:\/\/[^/"]+/g,
        (_, scheme: string) => `${scheme}s://fsn-1.example.net:8443`,
      );
      return new Response(text, { status: response.status, headers: response.headers });
    };
    // The browser's own class: the one of the mock swallows how a browser
    // refuses an address, and Chromium does it without a close event.
    const own = window.WebSocket;
    const define = Object.defineProperty;
    define(window, "WebSocket", { get: () => own, set: () => {}, configurable: true });
    Object.defineProperty = ((target: object, key: PropertyKey, value: PropertyDescriptor) =>
      target === window && key === "WebSocket"
        ? target
        : define(target, key, value)) as typeof Object.defineProperty;
  });
}

for (const [name, path] of [
  ["files", "/files?path=.&mock=servers"],
  ["console", "?mock=servers"],
] as const) {
  // Task: TASK-0704 AC-03
  test(`a page that was open before the change asks for a reload: ${name}`, async ({ page }) => {
    await moveTheNode(page);
    await page.goto(`/servers/srv_01jd0000000000000000000001${path}`);
    const hint = page.locator("[data-node-moved-hint]");
    await expect(hint).toContainText("The node has a new address");
    await expect(page.locator("[data-node-trust-hint]")).toHaveCount(0);
    await expectNoAxeViolations(page);
    await Promise.all([
      page.waitForEvent("load"),
      hint.getByRole("button", { name: "Reload the page" }).click(),
    ]);
  });
}

/** The session of someone who manages nodes without being a root admin. */
async function asNodeManager(page: Page) {
  await page.addInitScript(() => {
    const original = window.fetch.bind(window);
    const scope = { all: true, node_ids: [] };
    window.fetch = async (input, init) => {
      const response = await original(input, init);
      const url = input instanceof Request ? input.url : String(input);
      const path = new URL(url, location.href).pathname;
      if (!/\/(auth\/session|account\/admin-grants)$/.test(path) || !response.ok) return response;
      const body = await response.json();
      if (path.endsWith("/session")) body.user.root_admin = false;
      else {
        body.root = false;
        body.grants = ["admin.nodes.read", "admin.nodes.manage"].map((permission) => ({
          permission,
          scope,
        }));
      }
      return new Response(JSON.stringify(body), { status: 200, headers: response.headers });
    };
  });
}

const STATES = [
  { name: "form", ready: (page: Page) => open(page) },
  {
    name: "errors",
    ready: async (page: Page) => {
      await open(page);
      await retype(page, " ");
      await page.keyboard.press("Tab");
      await retype(page, "node-1");
      await page.keyboard.press("Enter");
      await expect(dialog(page).locator('[aria-invalid="true"]')).toHaveCount(2);
    },
  },
  {
    name: "warning",
    ready: async (page: Page) => {
      await open(page);
      await retype(page, LONG_NAME);
      await check(page, `https://proxy.${LONG_HOST}`);
      await expect(dialog(page).locator("[data-address-verdict]")).toBeFocused();
    },
  },
  {
    // Without the check, so without sudo: no browser goes to this address.
    name: "ipv6",
    ready: async (page: Page) => {
      await open(page);
      await page.keyboard.press("Tab");
      await retype(page, "https://[2001:db8:1234:5678:9abc:def0:1234:5678]:28443");
      await page.keyboard.press("Enter");
      await expect(dialog(page).locator('[data-address-verdict="ipv6_literal"]')).toBeFocused();
    },
  },
  {
    name: "moved",
    ready: async (page: Page) => {
      await open(page);
      await retype(page, LONG_NAME);
      await check(page, `https://${LONG_HOST}`);
      await expect(dialog(page).getByRole("heading")).toBeFocused();
    },
  },
  {
    name: "manager",
    ready: async (page: Page) => {
      await asNodeManager(page);
      await open(page);
      await expect(dialog(page).getByRole("textbox")).toHaveCount(1);
      await page.keyboard.press("Escape");
      await expect(dialog(page)).toBeHidden();
      await expect(row(page)).toContainText("nur ein Root-Admin");
    },
  },
] as const;

test.describe("reflow at 320 CSS px in German", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });
  for (const state of STATES) {
    // Task: TASK-0704 AC-04
    test(`no horizontal scroll: ${state.name}`, async ({ page }, testInfo) => {
      await state.ready(page);
      await waitForAnimations(page);
      await page.screenshot({ path: testInfo.outputPath(`identity-${state.name}-320.png`) });
      await expectNoHorizontalScroll(page);
      const box = state.name === "manager" ? row(page) : dialog(page);
      expect(await box.evaluate((element) => element.scrollWidth - element.clientWidth)).toBe(0);
    });
  }
});

for (const colorScheme of ["dark", "light"] as const) {
  test.describe(`axe in German, ${colorScheme}`, () => {
    test.use({ viewport: { width: 1440, height: 900 }, locale: "de-DE", colorScheme });
    for (const state of STATES) {
      // Task: TASK-0704 AC-04
      test(state.name, async ({ page }, testInfo) => {
        await state.ready(page);
        await waitForAnimations(page);
        await page.screenshot({
          path: testInfo.outputPath(`identity-${state.name}-${colorScheme}.png`),
        });
        await expectNoAxeViolations(page);
      });
    }
  });
}
