// TASK-0614 AC-06 (SPEC-0016 § Setup): API keys for tools made for Pterodactyl
// and Pelican (the format choice, the resource matrix, the identifier column)
// and the settings card "API compatibility". `compat=on` shows in the preview
// what a real panel hides until it answers such keys. Each view: axe in light
// and dark, the main path by keyboard, and no horizontal scroll at 320 CSS px
// with German text.
//
// HALVO_SHOTS=<dir> also writes screenshots (1280 and 390 px, light and dark).
import { expect, type Locator, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { MOCK_PASSWORD } from "./helpers";

const ACCOUNT = "/account/api-keys?mock=servers&compat=on";
const APPLICATION = "/admin/api-keys?mock=servers&compat=on";
const SETTINGS = "/admin/settings?mock=servers&compat=on#settings-compat";
const SHOTS = process.env.HALVO_SHOTS;

async function shoot(page: Page, name: string) {
  if (SHOTS === undefined) return;
  const size = page.viewportSize() ?? { width: 1280, height: 720 };
  for (const width of size.width === 320 ? [320] : [1280, 390]) {
    await page.setViewportSize({ width, height: 844 });
    await waitForAnimations(page);
    await page.evaluate(() => window.scrollTo({ top: 0, behavior: "instant" }));
    await page.screenshot({
      path: `${SHOTS}/${name}-${width}.png`,
      fullPage: true,
      animations: "disabled",
    });
  }
  await page.setViewportSize(size);
}

/** The state in both color schemes: axe, then the screenshots. */
async function check(page: Page, name: string) {
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme });
    await waitForAnimations(page);
    await expectNoAxeViolations(page);
    await shoot(page, `${name}-${colorScheme}`);
  }
  await page.emulateMedia({ colorScheme: "light" });
}

async function confirmSudo(page: Page) {
  const dialog = page.getByRole("dialog", { name: "Confirm it is you" });
  await expect(dialog).toBeVisible();
  await dialog.locator("input[type=password]").focus();
  await page.keyboard.type(MOCK_PASSWORD);
  await page.keyboard.press("Enter");
  await expect(dialog).toBeHidden();
}

/** Opens the form with the keyboard; the focus is on its heading. */
async function openForm(page: Page, heading: string) {
  await page.getByRole("button", { name: "New API key" }).first().press("Enter");
  await expect(page.getByRole("heading", { name: heading })).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(page.getByRole("textbox", { name: "Description" })).toBeFocused();
}

/** Every column of the key list is in view, also the last one with its button. */
async function expectWholeList(page: Page) {
  const hidden = await page.getByRole("table").evaluate((table) => {
    const box = table.parentElement ?? table;
    return box.scrollWidth - box.clientWidth;
  });
  expect(hidden).toBeLessThanOrEqual(0);
}

const row = (page: Page, name: string): Locator =>
  page.getByRole("radiogroup", { name, exact: true });

// Task: TASK-0614 AC-06
test("without the preview switch neither the choice nor the card is there", async ({ page }) => {
  await page.goto("/admin/api-keys?mock=servers");
  await page.getByRole("button", { name: "New API key" }).click();
  await expect(page.getByRole("textbox", { name: "Description" })).toBeVisible();
  await expect(page.getByRole("group", { name: "Format" })).toHaveCount(0);
  await page.goto("/admin/settings?mock=servers#network");
  await expect(page.getByRole("region", { name: "API rate limits" })).toBeVisible();
  await expect(page.getByRole("region", { name: "API compatibility" })).toHaveCount(0);
});

// Task: TASK-0614 AC-06
test("an account key for Pterodactyl by keyboard, shown once and listed by its identifier", async ({
  page,
}) => {
  await page.goto(ACCOUNT);
  await openForm(page, "New API key");
  await page.keyboard.type("Discord-Bot");
  await page.keyboard.press("Tab");
  await expect(page.getByRole("radio", { name: "Halvo" })).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(page.getByRole("radio", { name: "Pterodactyl" })).toBeChecked();
  await check(page, "compat-account-form");
  await page.getByRole("textbox", { name: "Description" }).press("Enter");
  await confirmSudo(page);

  const field = page.getByLabel("API key “Discord-Bot”");
  await expect(field).toHaveValue(/^ptlc_[A-Za-z0-9]{43}$/);
  const secret = await field.inputValue();
  await expect(page.getByRole("heading", { name: "Your new API key" })).toBeFocused();
  await expect(page.getByRole("region", { name: "Your new API key" })).toContainText(
    `your tool for Pterodactyl, with ${new URL(page.url()).origin} as the address of the panel`,
  );
  await check(page, "compat-account-created");
  await page.getByRole("button", { name: "I have stored the key" }).press("Enter");
  await expect(page.getByRole("button", { name: "New API key" })).toBeFocused();

  const listed = page.getByRole("row", { name: /^Discord-Bot/ });
  await expect(listed).toContainText(`${secret.slice(0, 16)}…`);
  await expect(listed).toContainText("Pterodactyl");
  await expect(page.getByRole("row", { name: /^Deploy-Skript/ })).toContainText(
    "halvo_k_abcdefgh…",
  );
  for (const width of [1100, 1280, 1680]) {
    await page.setViewportSize({ width, height: 720 });
    await expectWholeList(page);
  }
  // A fresh load without the switches keeps the key and shows nothing more of it.
  await page.goto("/account/api-keys");
  await expect(listed).toContainText(`${secret.slice(0, 16)}…`);
  expect(await page.content()).not.toContain(secret);
});

// Task: TASK-0614 AC-04 AC-06
test("an application key for Pelican by the resource matrix, by keyboard", async ({ page }) => {
  await page.goto(APPLICATION);
  await openForm(page, "New application API key");
  await page.keyboard.type("Abrechnung mit Pelican");
  await page.keyboard.press("Tab");
  await page.keyboard.press("ArrowDown");
  await page.keyboard.press("ArrowDown");
  await expect(page.getByRole("radio", { name: "Pelican" })).toBeChecked();
  await expect(page.getByRole("radiogroup")).toHaveCount(9);

  // Each resource is one Tab stop; the arrow keys choose its level.
  await row(page, "Users").getByRole("radio", { name: "None" }).focus();
  await page.keyboard.press("ArrowRight");
  await expect(row(page, "Users").getByRole("radio", { name: "Read", exact: true })).toBeChecked();
  await page.keyboard.press("Tab");
  await expect(row(page, "Servers").getByRole("radio", { name: "None" })).toBeFocused();

  // The levels stand in columns, also in the row without "Read".
  const left = async (name: string) =>
    (await row(page, name).getByRole("radio", { name: "Read and write" }).boundingBox())?.x;
  expect(await left("Databases of servers")).toBe(await left("Servers"));

  await row(page, "Databases of servers").getByRole("radio", { name: "None" }).focus();
  await page.keyboard.press("ArrowRight");
  await page.keyboard.press("Enter");
  const permissions = page.getByRole("group", { name: "Permissions" });
  await expect(permissions).toBeFocused();
  await expect(permissions).toHaveAccessibleDescription(/at least “Read” for the servers/);
  await check(page, "compat-matrix-error");

  await row(page, "Servers").getByRole("radio", { name: "None" }).focus();
  await page.keyboard.press("ArrowRight");
  await page.keyboard.press("Enter");
  await confirmSudo(page);
  await expect(page.getByLabel("API key “Abrechnung mit Pelican”")).toHaveValue(
    /^papp_[A-Za-z0-9]{43}$/,
  );
  await page.getByRole("button", { name: "I have stored the key" }).press("Enter");
  const listed = page.getByRole("row", { name: /^Abrechnung mit Pelican/ });
  await expect(listed).toContainText("Pelican");
  await listed.getByRole("button", { name: "3 permissions" }).press("Enter");
  await expect(
    page.getByRole("dialog", { name: "Permissions of “Abrechnung mit Pelican”" }),
  ).toBeVisible();
  await page.keyboard.press("Escape");

  await expectWholeList(page);

  // Deleting names the identifier and gives the focus back.
  const identifier = await listed.getByRole("cell").first().locator(".font-mono").textContent();
  await listed.getByRole("button", { name: /^Delete API key/ }).press("Enter");
  const dialog = page.getByRole("alertdialog");
  await expect(dialog).toContainText(identifier ?? "");
  await page.keyboard.press("Escape");
  await expect(listed.getByRole("button", { name: /^Delete API key/ })).toBeFocused();
  await check(page, "compat-list");
});

// Task: TASK-0614 AC-05 AC-06
test("the settings card by keyboard: a wrong address, then saved after the confirmation", async ({
  page,
}) => {
  await page.goto(SETTINGS);
  const card = page.getByRole("region", { name: "API compatibility" });
  await expect(card).toBeVisible();
  await card.getByRole("switch", { name: "Answer tools made for Pterodactyl and Pelican" }).focus();
  await page.keyboard.press("Space");
  const pages = card.getByLabel("Web pages that may call this API");
  await pages.fill("https://shop.example.com/cart");
  await page.keyboard.press("Enter");
  await expect(pages).toBeFocused();
  await expect(pages).toHaveAccessibleDescription(/separated by commas and without a path/);
  await check(page, "compat-settings-error");
  await pages.fill("https://shop.example.com");
  await page.keyboard.press("Enter");
  await confirmSudo(page);
  await expect(page.getByRole("status").filter({ hasText: "Settings saved." })).toBeVisible();
  await expect(
    card.getByRole("switch", { name: "Answer tools made for Pterodactyl and Pelican" }),
  ).not.toBeChecked();
  await check(page, "compat-settings");
  await card.getByRole("link", { name: "application API keys" }).press("Enter");
  await expect(page.getByRole("heading", { level: 1, name: "Application API keys" })).toBeVisible();
});

test.describe("German at 320 CSS px", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  /** The formal address: no informal pronoun in what this task shows. */
  async function expectFits(page: Page, scope: Locator, name: string) {
    await expectNoHorizontalScroll(page);
    await expect(scope).not.toContainText(/\b(du|dein|deine|deinen|deiner|dir|dich)\b/i);
    const cut = await scope.evaluate((element) =>
      [...element.querySelectorAll("label, legend, p, h2, span, a")]
        .filter((node) => node.scrollWidth > node.clientWidth + 1 && node.clientWidth > 1)
        .filter((node) => getComputedStyle(node).display !== "inline")
        .map((node) => node.textContent),
    );
    expect(cut).toEqual([]);
    await expectNoAxeViolations(page);
    await shoot(page, name);
  }

  // Task: TASK-0614 AC-06
  test("the form with the matrix, the new key and the list", async ({ page }) => {
    await page.goto(APPLICATION);
    await page.getByRole("button", { name: "Neuer API-Schlüssel" }).first().click();
    await page
      .getByRole("textbox", { name: "Beschreibung" })
      .fill("Abrechnungsmodul der Unternehmensgruppe für Kundenserver und Datenbanken");
    await page.getByRole("radio", { name: "Pterodactyl" }).check();
    const form = page.locator("main form");
    await expect(form.getByRole("radiogroup")).toHaveCount(6);
    await expectFits(page, form, "compat-de-form");
    await row(page, "Benutzer").getByRole("radio", { name: "Lesen und schreiben" }).check();
    await page.getByRole("button", { name: "Schlüssel erstellen" }).click();
    const dialog = page.getByRole("dialog", { name: /Bestätigen Sie/ });
    await dialog.locator("input[type=password]").fill(MOCK_PASSWORD);
    await page.keyboard.press("Enter");
    const panel = page.locator("[data-secret-panel]");
    await expect(panel).toBeVisible();
    await expectFits(page, panel, "compat-de-created");
    await panel.getByRole("button").last().click();
    const table = page.getByRole("table");
    await expect(table).toContainText(/ptla_[A-Za-z0-9]{11}…/);
    await expectFits(page, table, "compat-de-list");
  });

  // Task: TASK-0614 AC-06
  test("the settings card", async ({ page }) => {
    await page.goto(SETTINGS);
    const card = page.getByRole("region", { name: "API-Kompatibilität" });
    await expect(card).toBeVisible();
    await expectFits(page, card, "compat-de-settings");
  });
});
