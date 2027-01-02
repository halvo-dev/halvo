// TASK-0692 AC-02: what downloads from a URL may reach on a node, in the mock
// build: the keyboard alone, a refused entry with its rule, a long list and a
// locked node. Reflow at 320 CSS px in German and axe in both colour schemes.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";

const NODE = "/admin/nodes/node_01jd0000000000000000000001?tab=settings";
const EDITABLE = `${NODE}&mock=servers`;
const LOCKED = `${NODE}&mock=parity`;

const form = (page: Page) => page.locator("[data-node-pulls]");
const entries = (page: Page) => form(page).locator("[data-pull-entry]");

const TEXT = {
  en: {
    add: "Add address",
    save: "Save downloads",
    saved: "The settings for downloads were saved.",
  },
  de: {
    add: "Adresse hinzufügen",
    save: "Downloads speichern",
    saved: "Die Einstellungen für Downloads wurden gespeichert.",
  },
} as const;

/**
 * Adds entries with the keyboard: Enter on the button, then both fields. Each
 * text arrives at once, because 32 entries are some 600 single key presses.
 */
async function type(
  page: Page,
  list: readonly (readonly [string, string])[],
  text: { add: string } = TEXT.en,
) {
  const add = form(page).getByRole("button", { name: text.add });
  for (const [host, ports] of list) {
    await add.focus();
    await page.keyboard.press("Enter");
    await page.keyboard.insertText(host);
    await page.keyboard.press("Tab");
    await page.keyboard.insertText(ports);
  }
}

test.describe("keyboard and flows", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  // Task: TASK-0692 AC-02
  test("a refused entry shows its rule, and the corrected list is kept", async ({ page }) => {
    await page.goto(EDITABLE);
    await type(page, [
      ["10.20.0.0/16", "80, 443"],
      ["8.8.8.8", "443"],
      ["mirror.lan.example", "443"],
    ]);
    await page.keyboard.press("Enter");
    const refused = entries(page).nth(1);
    await expect(refused.locator("[data-entry-error=host]")).toContainText(
      "Private are 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 100.64.0.0/10 and fc00::/7",
    );
    await expect(form(page).locator("[data-entry-error]")).toHaveCount(1);
    await expect(refused.getByLabel("Address or name of entry 2")).toBeFocused();

    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.type("192.168.4.8");
    await page.keyboard.press("Enter");
    await expect(form(page).getByRole("status")).toHaveText(TEXT.en.saved);
    // Without a scenario in the URL the mock keeps what was saved.
    await page.goto(NODE);
    await expect(entries(page)).toHaveCount(3);
    await expect(form(page).getByLabel("Address or name of entry 2")).toHaveValue("192.168.4.8");
    await expect(form(page).getByLabel("Ports of entry 1")).toHaveValue("80, 443");
  });

  // Task: TASK-0692 AC-02
  test("a locked node shows its fields without a way to change them", async ({ page }) => {
    await page.goto(LOCKED);
    await expect(form(page).locator("[data-locked-field]")).toHaveCount(3);
    await expect(form(page).getByRole("button")).toHaveCount(0);
  });
});

const LONG_NAME = `${"spiegelserver-fuer-spielversionen.".repeat(5)}rechenzentrum.example`;

const STATES = [
  { name: "empty", path: EDITABLE, ready: async () => {} },
  {
    name: "refused",
    path: EDITABLE,
    ready: async (page: Page) => {
      await type(
        page,
        [
          [LONG_NAME, "443, 8443, 9443, 10443"],
          ["8.8.8.8", "0"],
        ],
        TEXT.de,
      );
      await page.keyboard.press("Enter");
      await expect(form(page).locator("[data-entry-error]")).toHaveCount(2);
    },
  },
  {
    name: "long-list",
    path: EDITABLE,
    ready: async (page: Page) => {
      const list = Array.from({ length: 32 }, (_, i) => [`10.20.${i}.0/24`, "80, 443"] as const);
      await type(page, list, TEXT.de);
      await expect(form(page).getByRole("button", { name: TEXT.de.add })).toBeDisabled();
      await page.keyboard.press("Enter");
      await expect(form(page).getByRole("status")).toHaveText(TEXT.de.saved);
    },
  },
  {
    name: "locked",
    path: LOCKED,
    ready: async (page: Page) => {
      await expect(form(page).locator("[data-locked-field]")).toHaveCount(3);
    },
  },
] as const;

test.describe("reflow at 320 CSS px in German", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });
  for (const state of STATES) {
    // Task: TASK-0692 AC-02
    test(`no horizontal scroll: ${state.name}`, async ({ page }, testInfo) => {
      await page.goto(state.path);
      await expect(form(page)).toBeVisible();
      await state.ready(page);
      await waitForAnimations(page);
      await expectNoHorizontalScroll(page);
      expect(await form(page).evaluate((box) => box.scrollWidth - box.clientWidth)).toBe(0);
      await form(page).screenshot({ path: testInfo.outputPath(`pulls-${state.name}-320.png`) });
    });
  }
});

for (const colorScheme of ["dark", "light"] as const) {
  test.describe(`axe in German, ${colorScheme}`, () => {
    test.use({ viewport: { width: 1440, height: 900 }, locale: "de-DE", colorScheme });
    for (const state of STATES) {
      // Task: TASK-0692 AC-02
      // AC: SPEC-0014 AC-15
      test(state.name, async ({ page }, testInfo) => {
        await page.goto(state.path);
        await expect(form(page)).toBeVisible();
        await state.ready(page);
        await waitForAnimations(page);
        await form(page).screenshot({
          path: testInfo.outputPath(`pulls-${state.name}-${colorScheme}.png`),
        });
        await expectNoAxeViolations(page);
      });
    }
  });
}
