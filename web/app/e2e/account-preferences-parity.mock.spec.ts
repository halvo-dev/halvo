// TASK-0599 AC-01 (F2-UI-03, F2-UI-04): the preferences of TASK-0508 and the
// own console font on /account/preferences in the mock build: they survive a
// reload, the server list follows them, the font upload checks and reports;
// keyboard, axe in light and dark, reflow at 320 CSS px with German text.
// The names of the profile are TASK-0639 AC-03.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";

const PAGE = "/account/preferences?mock=empty";
/** An sfnt header with one table entry: enough for the mock panel's check. */
const FONT = Buffer.concat([Buffer.from([0, 1, 0, 0]), Buffer.alloc(60)]);
/** The right first bytes and nothing behind them: only the panel can refuse it. */
const BROKEN_FONT = Buffer.from([0, 1, 0, 0, 0, 1]);

async function chooseFont(page: Page, button: string, buffer: Buffer, name = "mono.ttf") {
  const chooser = page.waitForEvent("filechooser");
  await page.getByRole("button", { name: button }).press("Enter");
  await (await chooser).setFiles({ name, mimeType: "font/ttf", buffer });
}

async function save(page: Page) {
  const bar = page.getByRole("region", { name: "Unsaved changes" });
  await bar.getByRole("button", { name: "Save" }).press("Enter");
  await expect(bar).toHaveCount(0);
}

test("saves every new preference by keyboard and keeps them after a reload", async ({ page }) => {
  await page.goto(PAGE);
  const display = page.getByRole("region", { name: "Display" });
  const list = page.getByRole("region", { name: "Server list" });
  await display.getByRole("radio", { name: "Sidebar on the left" }).focus();
  await page.keyboard.press("ArrowUp");
  await expect(display.getByRole("radio", { name: "Top bar and sidebar" })).toBeChecked();
  await display.getByLabel("Content width").selectOption("wide");
  await display.getByLabel("Button style").selectOption("icon");
  await list.getByRole("radio", { name: "Table" }).focus();
  await page.keyboard.press("ArrowRight");
  await list.getByLabel("Servers per page").fill("10");
  await list.getByRole("switch", { name: "Start in the admin area" }).press("Space");
  await expect(page.getByRole("region", { name: "Unsaved changes" })).toContainText(
    "6 unsaved changes",
  );
  await save(page);
  // The shell follows at once (TASK-0600), so nothing is left to announce.
  await expect(page.locator("[data-save-status]")).not.toContainText("Not used yet");
  await expect(page.locator("[data-navigation]")).toHaveAttribute("data-navigation", "mixed");

  await page.goto("/account/preferences");
  await expect(display.getByRole("radio", { name: "Top bar and sidebar" })).toBeChecked();
  await expect(display.getByLabel("Content width")).toHaveValue("wide");
  await expect(display.getByLabel("Button style")).toHaveValue("icon");
  await expect(list.getByRole("radio", { name: "Cards" })).toBeChecked();
  await expect(list.getByLabel("Servers per page")).toHaveValue("10");
  await expect(list.getByRole("switch", { name: "Start in the admin area" })).toBeChecked();
});

test("the server list opens as cards once they are chosen here", async ({ page }) => {
  await page.goto("/account/preferences?mock=servers");
  await page
    .getByRole("region", { name: "Server list" })
    .getByRole("radio", { name: "Cards" })
    .check();
  await save(page);
  await page.goto("/servers");
  await expect(page.getByRole("button", { name: "Cards" })).toHaveAttribute("aria-pressed", "true");
});

test("uploads, uses, replaces and removes a font; wrong files say why", async ({ page }) => {
  await page.goto(PAGE);
  const section = page.getByRole("region", { name: "Server console" });
  await expect(section.getByText(/A TTF or WOFF2 file of at most 1 MiB/)).toBeVisible();

  await chooseFont(page, "Upload a font", Buffer.from("<svg/>"), "drawing.ttf");
  await expect(section.getByRole("alert")).toHaveText(
    "This file is not a TTF or WOFF2 font. Choose another file.",
  );
  await chooseFont(page, "Upload a font", Buffer.concat([FONT, Buffer.alloc(1024 * 1024)]));
  await expect(section.getByRole("alert")).toHaveText(
    "The file is larger than 1 MiB. Choose a smaller font file.",
  );
  await chooseFont(page, "Upload a font", BROKEN_FONT);
  await expect(section.getByRole("alert")).toContainText(
    "The panel could not read this file as a font, so nothing was saved.",
  );
  await expect(section.getByText("No font is uploaded.")).toBeVisible();

  await chooseFont(page, "Upload a font", FONT);
  await expect(section.getByText("Your font was uploaded.")).toBeVisible();
  await expect(section.getByRole("alert")).toHaveCount(0);
  // The picked file never becomes a font of the page.
  expect(await page.evaluate(() => [...document.fonts].map((face) => face.family))).not.toContain(
    "mono",
  );
  await section.getByRole("switch", { name: "Use your own font" }).press("Space");
  await save(page);
  await chooseFont(page, "Replace the font", FONT);
  await expect(section.getByText("Your font was replaced.")).toBeVisible();
  await expect(section.getByRole("switch", { name: "Use your own font" })).toBeChecked();

  await section.getByRole("button", { name: "Remove the font" }).press("Enter");
  const dialog = page.getByRole("alertdialog", { name: "Remove your font?" });
  await dialog.getByRole("button", { name: "Remove the font" }).press("Enter");
  await expect(dialog).toBeHidden();
  await expect(section.getByText("Your font was removed.")).toBeVisible();
  await expect(section.getByRole("button", { name: "Upload a font" })).toBeFocused();
  await expect(section.getByRole("switch")).toHaveCount(0);
});

test("changes and clears the own names by keyboard; a refused one says so at its field", async ({
  page,
}) => {
  await page.goto("/account?mock=empty");
  const profile = page.getByRole("region", { name: "Profile" });
  const first = profile.getByLabel("First name");
  const last = profile.getByLabel("Last name");
  await expect(first).toHaveValue("Alex");
  await first.focus();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.press("Delete");
  await page.keyboard.press("Tab");
  await expect(last).toBeFocused();
  await page.keyboard.type("Dvořák");
  await page.keyboard.press("Enter");
  await expect(profile.getByText("Your name was saved.")).toBeVisible();

  await last.fill("Dvo\u202eřák");
  await last.press("Enter");
  await expect(profile.getByText(/It may contain an invisible character/)).toBeVisible();
  await expect(last).toBeFocused();
  await expect(last).toHaveAttribute("aria-invalid", "true");
  await expect(profile.getByText("Your name was saved.")).toHaveCount(0);

  // The refused name is not stored; coming back shows the saved ones.
  const sections = page.getByRole("navigation", { name: "Account sections" });
  await sections.getByRole("link", { name: "Preferences" }).click();
  await expect(page.getByRole("region", { name: "Display" })).toBeVisible();
  await sections.getByRole("link", { name: "Profile" }).click();
  await expect(last).toHaveValue("Dvořák");
  await expect(first).toHaveValue("");
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`axe: preferences with a font, an error and unsaved changes (${colorScheme})`, async ({
    page,
  }) => {
    await page.emulateMedia({ colorScheme });
    await page.goto(PAGE);
    const section = page.getByRole("region", { name: "Server console" });
    await chooseFont(page, "Upload a font", FONT);
    await expect(section.getByRole("switch", { name: "Use your own font" })).toBeVisible();
    await chooseFont(page, "Replace the font", BROKEN_FONT);
    await expect(section.getByRole("alert")).toBeVisible();
    await page.getByLabel("Servers per page").fill("500");
    await page
      .getByRole("region", { name: "Unsaved changes" })
      .getByRole("button", { name: "Save" })
      .click();
    await expect(page.getByText("Enter a whole number of servers from 1 to 100.")).toBeVisible();
    await expectNoAxeViolations(page);
  });

  test(`axe: the profile with the names (${colorScheme})`, async ({ page }) => {
    await page.emulateMedia({ colorScheme });
    await page.goto("/account?mock=empty");
    const profile = page.getByRole("region", { name: "Profile" });
    await expect(profile.getByLabel("First name")).toHaveValue("Alex");
    await profile.getByRole("button", { name: "Save name" }).click();
    await expect(profile.getByText("This is already your name.")).toBeVisible();
    await expectNoAxeViolations(page);
  });
}

for (const locale of ["en-US", "de-DE"]) {
  test.describe(`columns in ${locale}`, () => {
    test.use({ viewport: { width: 1440, height: 900 }, locale });

    test("are about equally long, so no card ends in a large empty area", async ({ page }) => {
      await page.goto(PAGE);
      await expect(page.locator("[data-settings-section]")).toHaveCount(5);
      // The cards of a row share the bottom edge (patterns.md "Card rows"): the
      // shorter column's last card takes the difference below its last row.
      const empty = await page
        .locator("[data-settings-section] > :last-child")
        .evaluateAll((cards) =>
          cards.map(
            (card) =>
              card.getBoundingClientRect().bottom -
              (card.lastElementChild?.getBoundingClientRect().bottom ?? 0),
          ),
        );
      expect(Math.max(...empty)).toBeLessThan(150);
    });
  });
}

test.describe("reflow at 320 CSS px with German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  test("preferences and profile do not scroll horizontally", async ({ page }) => {
    await page.goto(PAGE);
    await expect(page.getByRole("region", { name: "Serverliste" })).toBeVisible();
    await chooseFont(page, "Schriftart hochladen", FONT);
    await expect(page.getByRole("switch", { name: "Eigene Schriftart verwenden" })).toBeVisible();
    await chooseFont(page, "Schriftart ersetzen", BROKEN_FONT);
    await expect(page.locator("[data-console-font]").getByRole("alert")).toBeVisible();
    await expectNoHorizontalScroll(page);
    await page.goto("/account");
    const profile = page.getByRole("region", { name: "Profil" });
    await profile.getByLabel("Vorname").fill("Maximiliane-Friederike".repeat(3).slice(0, 64));
    await profile.getByLabel("Nachname").fill("W".repeat(65));
    await profile.getByRole("button", { name: "Namen speichern" }).click();
    await expect(profile.getByText("Der Name darf höchstens 64 Zeichen haben.")).toBeVisible();
    await expectNoHorizontalScroll(page);
    await profile.getByLabel("Nachname").fill("W".repeat(64));
    await profile.getByRole("button", { name: "Namen speichern" }).click();
    await expect(profile.getByText("Ihr Name wurde gespeichert.")).toBeVisible();
    await expectNoHorizontalScroll(page);
  });
});
