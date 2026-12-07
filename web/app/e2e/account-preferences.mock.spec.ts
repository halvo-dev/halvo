// TASK-0177 (SPEC-0009 D25, D77; P-AUTH-09): the account preferences on
// /account/preferences in the mock build — keyboard only, the language switch
// without a reload, the searchable time zone list, axe in light and dark, and
// reflow at 320 CSS px with German text in the formal "Sie".
import AxeBuilder from "@axe-core/playwright";
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";

/** What the app stores in the browser, without the mock panel's own state. */
async function appStorage(page: Page): Promise<string> {
  return page.evaluate(() =>
    JSON.stringify(
      Object.entries({ ...window.sessionStorage, ...window.localStorage }).filter(
        ([key]) => !key.startsWith("halvo.mock-"),
      ),
    ),
  );
}

test("switches to German and a searched time zone by keyboard, and keeps both after a reload", async ({
  page,
}) => {
  await page.goto("/account/preferences?mock=empty");
  const region = page.getByRole("region", { name: "Language and time zone" });
  const english = region.getByRole("radio", { name: "English" });
  await expect(english).toBeChecked();
  await english.focus();
  await page.keyboard.press("ArrowRight");
  await expect(region.getByRole("radio", { name: "Deutsch" })).toBeChecked();

  await page.keyboard.press("Tab");
  const zone = region.getByRole("combobox", { name: "Time zone" });
  await expect(zone).toBeFocused();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.type("tokyo");
  await expect(page.getByRole("option", { name: /Asia\/Tokyo/ })).toBeVisible();
  await page.keyboard.press("Enter");
  await expect(zone).toHaveValue("Asia/Tokyo");

  // TASK-0288: the save bar counts both changes and saves them at once.
  const bar = page.getByRole("region", { name: "Unsaved changes" });
  await expect(bar).toContainText("2 unsaved changes");
  await bar.getByRole("button", { name: "Save" }).focus();
  await page.keyboard.press("Enter");

  // The UI switches at once; focus goes back to the first changed field.
  await expect(page.getByRole("heading", { level: 1, name: "Kontoeinstellungen" })).toBeVisible();
  await expect(page.locator("html")).toHaveAttribute("lang", "de");
  const german = page.getByRole("region", { name: "Sprache und Zeitzone" });
  await expect(
    page.getByRole("status").filter({ hasText: "Ihre Einstellungen wurden gespeichert." }),
  ).toBeVisible();
  await expect(german.getByRole("radio", { name: "Deutsch" })).toBeFocused();
  await expect(page.getByRole("region", { name: "Ungespeicherte Änderungen" })).toHaveCount(0);
  expect(page.url()).not.toContain("Tokyo");

  // A fresh page load (without ?mock=, which would reset the mock panel).
  await page.goto("/account/preferences");
  const reloaded = page.getByRole("region", { name: "Sprache und Zeitzone" });
  await expect(reloaded.getByRole("radio", { name: "Deutsch" })).toBeChecked();
  await expect(reloaded.getByRole("combobox", { name: "Zeitzone" })).toHaveValue("Asia/Tokyo");
  // The browser keeps only the chosen language; the zone lives in the account.
  expect(await page.evaluate(() => window.localStorage.getItem("halvo.locale"))).toBe("de");
  expect(await appStorage(page)).not.toContain("Asia/Tokyo");
});

test("checks the display ranges, focuses the wrong field and saves the fix", async ({ page }) => {
  await page.goto("/account/preferences?mock=empty");
  const display = page.getByRole("region", { name: "Display" });
  const console_ = page.getByRole("region", { name: "Server console" });
  const size = console_.getByLabel("Font size in pixels");
  await size.fill("30");
  await page
    .getByRole("region", { name: "Unsaved changes" })
    .getByRole("button", { name: "Save" })
    .click();
  await expect(size).toBeFocused();
  await expect(size).toHaveAttribute("aria-invalid", "true");
  await expect(console_.getByText("Enter a whole number of pixels from 10 to 24.")).toBeVisible();
  await expect(page.getByRole("region", { name: "Unsaved changes" }).getByRole("alert")).toHaveText(
    "Check the marked fields.",
  );

  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.type("18");
  await display.getByLabel("Units for memory and disk sizes").selectOption("decimal");
  await page
    .getByRole("region", { name: "Unsaved changes" })
    .getByRole("button", { name: "Save" })
    .click();
  await expect(
    page.getByRole("status").filter({ hasText: "Your preferences were saved." }),
  ).toBeVisible();
  await expect(size).toHaveAttribute("aria-invalid", "false");

  await page.goto("/account/preferences");
  await expect(
    page.getByRole("region", { name: "Server console" }).getByLabel("Font size in pixels"),
  ).toHaveValue("18");
});

test("turns the security notices off with the keyboard", async ({ page }) => {
  await page.goto("/account/preferences?mock=empty");
  const notices = page.getByRole("region", { name: "Security notices" });
  const toggle = notices.getByRole("switch", { name: "Email me when my sign-in changes" });
  await toggle.focus();
  await page.keyboard.press("Space");
  await expect(toggle).not.toBeChecked();
  // The save bar follows in the tab order (Discard, then Save).
  await page.keyboard.press("Tab");
  const bar = page.getByRole("region", { name: "Unsaved changes" });
  await expect(bar.getByRole("button", { name: "Discard" })).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(bar.getByRole("button", { name: "Save" })).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(
    page.getByRole("status").filter({
      hasText: "Security notices are off; critical notices are still sent.",
    }),
  ).toBeVisible();
  // The bar is gone; focus is back on the switch, not on <body>.
  await expect(toggle).toBeFocused();
});

test("a signed-out visit goes to the sign-in page", async ({ page }) => {
  await page.goto("/account/preferences?mock=fresh");
  await expect(page).toHaveURL(/\/login/);
});

for (const colorScheme of ["light", "dark"] as const) {
  const states: { name: string; open: (page: Page) => Promise<void> }[] = [
    {
      name: "/account/preferences",
      open: async (page) => {
        await page.goto("/account/preferences?mock=empty");
        await expect(page.getByRole("radio", { name: "English" })).toBeChecked();
      },
    },
    {
      name: "field errors",
      open: async (page) => {
        await page.goto("/account/preferences?mock=empty");
        const console_ = page.getByRole("region", { name: "Server console" });
        await console_.getByLabel("Lines kept for scrolling back").fill("12");
        await page
          .getByRole("region", { name: "Unsaved changes" })
          .getByRole("button", { name: "Save" })
          .click();
        await expect(console_.getByText(/Enter a whole number of lines/)).toBeVisible();
      },
    },
    {
      name: "loading",
      open: async (page) => {
        await page.goto("/account/preferences?mock=loading");
        await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      },
    },
  ];
  for (const state of states) {
    test(`axe: ${state.name} (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await state.open(page);
      await expectNoAxeViolations(page);
    });
  }
}

for (const colorScheme of ["light", "dark"] as const) {
  // While the typeable list is open, Base UI hides everything outside the input
  // and the list from assistive technology (aria-hidden) until focus leaves; a
  // whole-page scan then reports that hidden page, so this state is scanned
  // for the list itself and the combobox semantics are checked directly.
  test(`axe: the open time zone list (${colorScheme})`, async ({ page }) => {
    await page.emulateMedia({ colorScheme });
    await page.goto("/account/preferences?mock=empty");
    const zone = page.getByRole("combobox", { name: "Time zone" });
    await zone.fill("europe");
    await expect(page.getByRole("option", { name: /Europe\/Berlin/ })).toBeVisible();
    await expect(zone).toHaveAttribute("aria-expanded", "true");
    const listbox = page.getByRole("listbox");
    await expect(zone).toHaveAttribute("aria-controls", (await listbox.getAttribute("id")) ?? "");
    const results = await new AxeBuilder({ page })
      .include("[role=listbox]")
      .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa", "best-practice"])
      .analyze();
    expect(results.violations).toEqual([]);
    // Escape closes the list and the page is whole again.
    await page.keyboard.press("Escape");
    await expect(listbox).toBeHidden();
    await expectNoAxeViolations(page);
  });
}

test.describe("reflow at 320 CSS px with German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  test("the page with errors and the open time zone list does not scroll horizontally", async ({
    page,
  }) => {
    await page.goto("/account/preferences?mock=empty");
    await expect(page.getByRole("heading", { level: 1, name: "Kontoeinstellungen" })).toBeVisible();
    const display = page.getByRole("region", { name: "Serverkonsole" });
    await display.getByLabel("Zeilen zum Zurückscrollen").fill("1");
    await page
      .getByRole("region", { name: "Ungespeicherte Änderungen" })
      .getByRole("button", { name: "Speichern" })
      .click();
    await expect(
      display.getByText("Geben Sie eine ganze Zahl an Zeilen von 500 bis 100.000 ein."),
    ).toBeVisible();
    await expectNoHorizontalScroll(page);

    await page.getByRole("combobox", { name: "Zeitzone" }).fill("america");
    await expect(
      page
        .getByRole("option", { name: /America\/Argentina\/ComodRivadavia|America\/Argentina/ })
        .first(),
    ).toBeVisible();
    await expectNoHorizontalScroll(page);
    const popup = page.getByRole("listbox");
    expect(
      await popup.evaluate((element) => element.scrollWidth - element.clientWidth),
    ).toBeLessThanOrEqual(0);
  });
});
