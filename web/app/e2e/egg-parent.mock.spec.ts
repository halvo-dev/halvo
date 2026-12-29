// TASK-0673: eggs that take parts from another egg. AC-01: the import from a
// file and from a URL leads to the choice of the parent. AC-02: an update from
// the source asks for it again and changes the same egg. Keyboard, German at
// 320 CSS px with long egg names, and axe in both colour schemes.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";

const IMPORT = "/admin/eggs/import?mock=eggs-many";
/** The mock treats an egg whose text or URL contains "child" as one with a parent. */
const CHILD = {
  name: "egg-child.json",
  mimeType: "application/json",
  buffer: Buffer.from('{"name":"child"}'),
};
/** Its install script comes from another egg than its configuration. */
const CHILD_OF_TWO = { ...CHILD, buffer: Buffer.from('{"name":"child-of-two"}') };
const CHILD_URL = "https://eggs.example.com/child.json";
const LONG_PARENT = "Forge-Modpack-Server mit automatischer Mod-Synchronisierung und Weltsicherung";

const field = (page: Page) => page.getByRole("combobox", { name: "Parent egg" });
const review = (page: Page) =>
  expect(page.getByRole("heading", { level: 2, name: "Import preview" })).toBeFocused();

test.describe("choosing the parent", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  // Task: TASK-0673 AC-01
  test("imports a file with its parent, from the keyboard", async ({ page }) => {
    await page.goto(IMPORT);
    await page.getByLabel("Egg file").setInputFiles(CHILD);
    await page.getByRole("button", { name: "Show preview" }).focus();
    await page.keyboard.press("Enter");
    await review(page);
    await expect(page.locator("[data-egg-parent=both]")).toContainText('the parent egg "7"');
    await expect(page.getByRole("button", { name: "Save egg" })).toBeDisabled();

    // The choice is the first thing after the heading.
    await page.keyboard.press("Tab");
    await expect(field(page)).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(page.getByRole("button", { name: "Import with this parent" })).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(field(page)).toBeFocused();
    await expect(field(page)).toHaveAttribute("aria-invalid", "true");
    await page.keyboard.type("Purpur");
    await expect(field(page).locator("option:checked")).toHaveText("Purpur");
    await page.keyboard.press("Tab");
    await page.keyboard.press("Enter");

    await expect(page.locator("[data-egg-parent]")).toHaveCount(0);
    await review(page);
    await expect(page.locator("dd", { hasText: /^Purpur$/ })).toBeVisible();
    await page.getByRole("button", { name: "Save egg" }).focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("heading", { level: 1, name: "Paper fork" })).toBeVisible();
  });

  // Task: TASK-0673 AC-01 AC-02
  test("imports a URL with its parent and later updates the same egg", async ({ page }) => {
    await page.goto(IMPORT);
    await page.getByLabel("Fetch from a URL").check();
    await page.getByLabel("Egg URL").fill(CHILD_URL);
    await page.getByRole("button", { name: "Show preview" }).click();
    await field(page).selectOption({ label: "Purpur" });
    await page.getByRole("button", { name: "Import with this parent" }).click();
    await page.getByRole("button", { name: "Save egg" }).click();
    await expect(page.getByRole("heading", { level: 1, name: "Paper fork" })).toBeVisible();
    const egg = new URL(page.url()).pathname;

    await page.getByRole("button", { name: "Update from source" }).click();
    await expect(page.locator("[data-egg-parent=both]")).toBeVisible();
    await expect(field(page).locator("option", { hasText: "Paper fork" })).toHaveCount(0);
    // The address keeps the egg, so a reload does not lose the way.
    await page.reload();
    await field(page).selectOption({ label: LONG_PARENT });
    await page.getByRole("button", { name: "Import with this parent" }).click();
    await expect(page.getByText("Updates an existing egg (version 1)")).toBeVisible();
    await page.getByRole("checkbox", { name: /I reviewed these changes/ }).check();
    await page.getByRole("button", { name: "Update egg" }).click();
    await expect(page.getByRole("heading", { level: 1, name: "Paper fork" })).toBeVisible();
    expect(new URL(page.url()).pathname).toBe(egg);
  });

  // Task: TASK-0673 AC-01
  test("asks for the file again after a reload", async ({ page }) => {
    await page.goto(IMPORT);
    await page.getByLabel("Egg file").setInputFiles(CHILD);
    await page.getByRole("button", { name: "Show preview" }).click();
    await expect(field(page)).toBeVisible();
    await page.reload();
    await page
      .getByRole("region", { name: "Parent egg" })
      .getByRole("link", { name: "Start a new import" })
      .click();
    await expect(page.getByRole("heading", { level: 1, name: "Import egg" })).toBeVisible();
  });
});

async function openChoice(page: Page, file = CHILD) {
  await page.goto(IMPORT);
  await page.getByLabel("Egg-Datei").setInputFiles(file);
  await page.getByRole("button", { name: "Vorschau anzeigen" }).click();
  await expect(page.locator("[data-egg-parent=both]")).toBeVisible();
}

const STATES = [
  {
    name: "choice",
    ready: async (page: Page) => {
      await openChoice(page);
      await page
        .getByRole("combobox", { name: "Übergeordnetes Egg" })
        .selectOption({ label: LONG_PARENT });
    },
  },
  {
    name: "choice-error",
    ready: async (page: Page) => {
      await openChoice(page);
      await page.getByRole("button", { name: "Mit diesem Egg importieren" }).click();
      await expect(page.getByText("Wählen Sie das übergeordnete Egg aus.")).toBeVisible();
    },
  },
  {
    name: "script-missing",
    ready: async (page: Page) => {
      await openChoice(page, CHILD_OF_TWO);
      await page
        .getByRole("combobox", { name: "Übergeordnetes Egg" })
        .selectOption({ label: LONG_PARENT });
      await page.getByRole("button", { name: "Mit diesem Egg importieren" }).click();
      await expect(page.getByText(/^Das Installationsskript fehlt noch\./)).toBeVisible();
    },
  },
  {
    name: "imported",
    ready: async (page: Page) => {
      await openChoice(page);
      await page
        .getByRole("combobox", { name: "Übergeordnetes Egg" })
        .selectOption({ label: LONG_PARENT });
      await page.getByRole("button", { name: "Mit diesem Egg importieren" }).click();
      await expect(page.locator("dd", { hasText: LONG_PARENT })).toBeVisible();
    },
  },
  {
    name: "source-gone",
    ready: async (page: Page) => {
      await openChoice(page);
      await page.reload();
      await expect(
        page
          .getByRole("region", { name: "Übergeordnetes Egg" })
          .getByRole("link", { name: "Neuen Import starten" }),
      ).toBeVisible();
    },
  },
] as const;

test.describe("reflow at 320 CSS px in German", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });
  for (const state of STATES) {
    // Task: TASK-0673 AC-01
    test(`no horizontal scroll: ${state.name}`, async ({ page }) => {
      await state.ready(page);
      await waitForAnimations(page);
      await expectNoHorizontalScroll(page);
      const cut = await page
        .locator("main [role=region]")
        .evaluateAll((boxes) =>
          boxes.filter((box) => box.scrollWidth > box.clientWidth + 1).map((box) => box.className),
        );
      expect(cut).toEqual([]);
    });
  }
});

for (const [width, height] of [
  [1440, 900],
  [320, 640],
] as const) {
  test.describe(`${width} px`, () => {
    test.use({ viewport: { width, height }, locale: "de-DE" });
    for (const colorScheme of ["dark", "light"] as const) {
      for (const state of STATES) {
        // Task: TASK-0673 AC-01
        test(`axe and screenshot: ${state.name} (${colorScheme})`, async ({ page }, testInfo) => {
          await page.emulateMedia({ colorScheme });
          await state.ready(page);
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
