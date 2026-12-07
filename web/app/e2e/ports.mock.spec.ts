// TASK-0297 (page audit P-09): the node ports page (table grouped by address,
// bulk bar, create dialog, owner range card) and the server network tab
// (primary first, inline notes). Keyboard flows for the dialog, the bulk bar
// and the inline edit, reflow at 320 CSS px in German, axe in both colour
// schemes and screenshots at 1440 and 390 px for the task's Results.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";

const NODE_PORTS = "/admin/nodes/node_01jd0000000000000000000001/allocations";
const NETWORK = "/servers/srv_01jd0000000000000000000001/network";

const STATES = [
  {
    name: "node-ports",
    path: `${NODE_PORTS}?mock=servers`,
    ready: (page: Page) => page.locator("[data-slot=table]"),
  },
  {
    name: "node-ports-empty",
    path: `${NODE_PORTS}?mock=servers&assigned=free&port=30000`,
    ready: (page: Page) => page.locator("[data-empty=node-allocations]"),
  },
  {
    name: "server-network",
    path: `${NETWORK}?mock=servers`,
    ready: (page: Page) => page.locator("[data-primary=true]"),
  },
] as const;

test.describe("keyboard", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  test("create ports through the dialog with the keyboard only", async ({ page }) => {
    await page.goto(`${NODE_PORTS}?mock=servers`);
    await expect(page.getByRole("table", { name: "Ports of node-1" })).toBeVisible();
    const trigger = page.getByRole("button", { name: "Create ports" });
    await trigger.focus();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog", { name: "Create ports on node-1" });
    await expect(dialog).toBeVisible();
    await expect(dialog.getByLabel("Address, CIDR or hostname")).toBeFocused();
    await page.keyboard.type("203.0.113.7");
    await page.keyboard.press("Tab");
    await page.keyboard.type("27000-27002");
    await page.keyboard.press("Enter");
    await expect(dialog).toBeHidden();
    await expect(page.getByRole("status").filter({ hasText: "Ports created: 3." })).toBeVisible();
    await expect(page.locator('[data-address="203.0.113.7"]')).toBeVisible();
  });

  test("select free ports, the bulk bar appears and Escape keeps the focus", async ({ page }) => {
    await page.goto(`${NODE_PORTS}?mock=servers`);
    const table = page.getByRole("table", { name: "Ports of node-1" });
    await table.getByRole("checkbox", { name: "Select 203.0.113.5:25566" }).check();
    const bar = page.locator("[data-bulk-bar]");
    await expect(bar).toContainText("1 port selected");
    const remove = bar.getByRole("button", { name: "Delete 1 selected" });
    await remove.focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("alertdialog")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(remove).toBeFocused();
    await bar.getByRole("button", { name: "Clear selection" }).click();
    await expect(bar).toBeHidden();
    await expect(page.getByRole("heading", { level: 2, name: "Ports" })).toBeFocused();
  });

  // WCAG 2.2 SC 2.4.11 (TASK-0298): a row reached with Tab never sits under
  // the sticky bulk bar.
  test("focus is not obscured by the sticky bulk bar while tabbing", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 520 });
    await page.goto(`${NODE_PORTS}?mock=servers`);
    const table = page.getByRole("table", { name: "Ports of node-1" });
    const first = table.getByRole("checkbox", { name: "Select 203.0.113.5:25566" });
    await first.check();
    const bar = page.locator("[data-bulk-bar]");
    await expect(bar).toBeVisible();
    await first.focus();
    let checked = 0;
    for (let step = 0; step < 40; step += 1) {
      await page.keyboard.press("Tab");
      const inTable = await page.evaluate(() => document.activeElement?.closest("table") !== null);
      if (!inTable) break;
      const focused = await page.evaluate(() => {
        const rect = document.activeElement?.getBoundingClientRect();
        return rect === undefined ? undefined : { top: rect.top, bottom: rect.bottom };
      });
      const barBox = await bar.boundingBox();
      expect(focused).toBeDefined();
      expect(barBox).not.toBeNull();
      if (focused !== undefined && barBox !== null) {
        expect(focused.bottom).toBeLessThanOrEqual(barBox.y + 1);
      }
      checked += 1;
    }
    expect(checked).toBeGreaterThan(3);
  });

  test("edit notes inline: Escape cancels, Enter saves, focus returns", async ({ page }) => {
    await page.goto(`${NETWORK}?mock=servers`);
    const rows = page.getByRole("list", { name: "Ports of Lobby" }).getByRole("listitem");
    await expect(rows.first()).toHaveAttribute("data-primary", "true");
    const edit = page.getByRole("button", { name: "Edit notes: 203.0.113.5:19132" });
    await edit.focus();
    await page.keyboard.press("Enter");
    const field = page.getByLabel("Notes for 203.0.113.5:19132");
    await expect(field).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(field).toBeHidden();
    await expect(edit).toBeFocused();
    await page.keyboard.press("Enter");
    await field.fill("Bedrock über Geyser");
    await page.keyboard.press("Enter");
    await expect(page.getByText("Notes saved.")).toBeVisible();
    await expect(page.getByText("Bedrock über Geyser")).toBeVisible();
    await expect(edit).toBeFocused();
  });
});

test.describe("reflow at 320 CSS px in German", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });
  for (const [path, text] of [
    [`${NODE_PORTS}?mock=servers`, "Ports anlegen"],
    [`${NETWORK}?mock=servers`, "Port hinzufügen"],
  ] as const) {
    test(`no horizontal scroll: ${path}`, async ({ page }) => {
      await page.goto(path);
      await expect(page.getByText(text).first()).toBeVisible();
      await expectNoHorizontalScroll(page);
    });
  }
});

for (const [width, height] of [
  [1440, 900],
  [390, 844],
] as const) {
  test.describe(`${width} px`, () => {
    test.use({ viewport: { width, height }, locale: "de-DE" });
    for (const colorScheme of ["dark", "light"] as const) {
      for (const state of STATES) {
        test(`axe and screenshot: ${state.name} (${colorScheme})`, async ({ page }, testInfo) => {
          await page.emulateMedia({ colorScheme });
          await page.goto(state.path);
          await expect(state.ready(page)).toBeVisible();
          await waitForAnimations(page);
          await expectNoAxeViolations(page);
          await page.screenshot({
            path: testInfo.outputPath(`${state.name}-${width}-${colorScheme}.png`),
            fullPage: true,
          });
        });
      }
    }
  });
}
