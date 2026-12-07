// SPEC-0014 D70, AC-04 (TASK-0183): the node maintenance notice on a server page
// and the admin toggle on the node page in the mock build — axe in both colour
// schemes for every state, the toggle with the keyboard only (focus in the
// confirmation dialog and back on the toggle), and reflow at 320 CSS px with
// the German texts (Sie).
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";

const NODE = "/admin/nodes/node_01jd0000000000000000000001";
const SERVER = "/servers/srv_01jd0000000000000000000001";

function maintenanceSection(page: Page) {
  return page.getByRole("region", { name: /^(Maintenance mode|Wartungsmodus)$/ });
}

const states: { name: string; open: (page: Page) => Promise<void> }[] = [
  {
    name: "server page with the maintenance notice",
    open: async (page) => {
      await page.goto(`${SERVER}?mock=node-maintenance`);
      await expect(page.locator("[data-banner=node-maintenance]")).toBeVisible();
    },
  },
  {
    // Review rv0183 M2: the Files page and the editor are outside ServerFrame.
    name: "files page with the maintenance notice and the refused token",
    open: async (page) => {
      await page.goto(`${SERVER}/files?mock=node-maintenance`);
      await expect(page.locator("[data-banner=node-maintenance]")).toBeVisible();
      await expect(
        page
          .getByText("The node of this server is in maintenance. Please try again later.")
          .first(),
      ).toBeVisible();
    },
  },
  {
    name: "file editor with the maintenance notice",
    open: async (page) => {
      await page.goto(`${SERVER}/files/edit?path=server.properties&mock=node-maintenance`);
      await expect(page.locator("[data-banner=node-maintenance]")).toBeVisible();
    },
  },
  {
    name: "node page in maintenance",
    open: async (page) => {
      await page.goto(`${NODE}?tab=settings&mock=node-maintenance`);
      await expect(maintenanceSection(page).locator("[data-maintenance=on]")).toBeVisible();
    },
  },
  {
    name: "node page with the confirmation dialog",
    open: async (page) => {
      await page.goto(`${NODE}?tab=settings&mock=servers`);
      await maintenanceSection(page)
        .getByRole("button", { name: "Turn on maintenance mode" })
        .click();
      await expect(page.getByRole("alertdialog")).toBeVisible();
    },
  },
];

for (const colorScheme of ["light", "dark"] as const) {
  for (const state of states) {
    test(`axe: ${state.name} (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await state.open(page);
      await expectNoAxeViolations(page);
    });
  }
}

test("turns maintenance on and off with the keyboard; the server shows the notice", async ({
  page,
}) => {
  await page.goto(`${NODE}?tab=settings&mock=servers`);
  const section = maintenanceSection(page);
  const turnOn = section.getByRole("button", { name: "Turn on maintenance mode" });
  await turnOn.focus();
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("alertdialog", { name: /^Turn on maintenance mode for / });
  await expect(dialog).toBeVisible();
  // Escape cancels and returns focus to the toggle.
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();
  await expect(turnOn).toBeFocused();

  await page.keyboard.press("Enter");
  await expect(dialog).toBeVisible();
  const confirm = dialog.getByRole("button", { name: "Turn on maintenance mode" });
  await confirm.focus();
  await page.keyboard.press("Enter");
  await expect(dialog).toBeHidden();
  await expect(section.getByRole("status")).toHaveText("Maintenance mode is on.");
  const turnOff = section.getByRole("button", { name: "Turn off maintenance mode" });
  await expect(turnOff).toBeFocused();

  // The mock keeps its state in sessionStorage while no ?mock= is given.
  await page.goto(SERVER);
  await expect(page.locator("[data-banner=node-maintenance]")).toBeVisible();

  await page.goto(`${NODE}?tab=settings`);
  await maintenanceSection(page).getByRole("button", { name: "Turn off maintenance mode" }).focus();
  await page.keyboard.press("Enter");
  await expect(maintenanceSection(page).getByRole("status")).toHaveText(
    "Maintenance mode is off. The servers can be used again.",
  );
  await page.goto(SERVER);
  await expect(page.getByRole("heading", { level: 1, name: "Lobby" })).toBeVisible();
  await expect(page.locator("[data-banner=node-maintenance]")).toHaveCount(0);
});

test.describe("reflow at 320 CSS px with the German texts", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  test("server notice", async ({ page }) => {
    await page.goto(`${SERVER}?mock=node-maintenance`);
    const banner = page.locator("[data-banner=node-maintenance]");
    await expect(banner).toContainText("Bitte versuchen Sie es später erneut.");
    await expectNoHorizontalScroll(page);
  });

  test("node toggle and dialog", async ({ page }) => {
    await page.goto(`${NODE}?tab=settings&mock=servers`);
    const section = maintenanceSection(page);
    await expect(section).toContainText("Schalten Sie den Wartungsmodus ein");
    await expectNoHorizontalScroll(page);
    await section.getByRole("button", { name: "Wartungsmodus einschalten" }).click();
    const dialog = page.getByRole("alertdialog");
    await expect(dialog).toContainText("bis Sie den Wartungsmodus ausschalten");
    await expectNoHorizontalScroll(page);
    const box = await dialog.boundingBox();
    expect(box?.width ?? 0).toBeLessThanOrEqual(320);
  });
});
