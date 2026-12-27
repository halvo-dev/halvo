// TASK-0595: egg administration in the mock build. AC-01: export with its
// report and duplicate, from the keyboard. AC-02: update markers and the bulk
// update with one result per egg. Shell mode in the import preview. Reflow at
// 320 CSS px in German and axe in both colour schemes, with screenshots.
import { readFile } from "node:fs/promises";
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";

const LIST = "/admin/eggs?mock=eggs-many&mock-eggs=updates";
const LIST_WITHOUT = "/admin/eggs?mock=eggs-many";
/** Paper of the `eggs-many` scenario: imported, two startup commands, an update URL with a token. */
const EGG = "/admin/eggs/egg_01jd0000000000000000000101?mock=eggs-many&mock-eggs=updates";
const IMPORT = "/admin/eggs/import?mock=servers";

/** Pastes an egg the mock imports in shell mode and opens its preview. */
async function openShellPreview(page: Page, locale: "en" | "de") {
  const de = locale === "de";
  await page.goto(IMPORT);
  await page.getByLabel(de ? "Inhalt einfügen" : "Paste the content").check();
  await page.getByLabel(de ? "Egg-Inhalt" : "Egg content").fill('{"startup":"shell"}');
  await page.getByRole("button", { name: de ? "Vorschau anzeigen" : "Show preview" }).click();
  await expect(page.locator("[data-shell-mode=preview]")).toBeVisible();
}

test.describe("keyboard and flows", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  // Task: TASK-0595 AC-01
  test("exports an egg and names what the format leaves out", async ({ page }) => {
    await page.goto(EGG);
    const trigger = page.getByRole("button", { name: "Export" });
    await trigger.focus();
    await page.keyboard.press("Enter");
    const sheet = page.getByRole("dialog", { name: "Export Paper" });
    await expect(sheet.locator("[data-export-complete]")).toBeVisible();
    await sheet.getByRole("radio", { name: "Halvo" }).focus();
    await page.keyboard.press("ArrowDown");
    await expect(sheet.getByRole("radio", { name: "Pelican" })).toBeChecked();
    await page.keyboard.press("ArrowDown");
    await expect(sheet.getByRole("radio", { name: "Pterodactyl" })).toBeChecked();
    await expect(sheet.getByRole("radio", { name: "YAML" })).toHaveCount(0);
    await expect(sheet.locator("[data-export-lossy]")).toContainText("/startup/1");

    const downloading = page.waitForEvent("download");
    await sheet.getByRole("button", { name: "Download file" }).focus();
    await page.keyboard.press("Enter");
    const download = await downloading;
    expect(download.suggestedFilename()).toBe("egg-paper.json");
    const file = await readFile(await download.path(), "utf8");
    expect(JSON.parse(file)).toMatchObject({ format: "ptdl_v2" });
    await expect(sheet.getByText("egg-paper.json was saved.")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(sheet).toBeHidden();
    await expect(trigger).toBeFocused();
  });

  // Task: TASK-0595 AC-01
  test("duplicates an egg under the name that is asked for", async ({ page }) => {
    await page.goto(EGG);
    await page.getByRole("button", { name: "Duplicate" }).focus();
    await page.keyboard.press("Enter");
    const sheet = page.getByRole("dialog", { name: "Duplicate Paper" });
    const name = sheet.getByLabel("Name of the copy");
    await expect(name).toBeFocused();
    await expect(name).toHaveValue("Copy of Paper");
    await name.fill("");
    await page.keyboard.press("Enter");
    await expect(name).toBeFocused();
    await expect(name).toHaveAttribute("aria-invalid", "true");
    await page.keyboard.type("Paper Lobby");
    await page.keyboard.press("Enter");
    await expect(page.getByRole("heading", { level: 1, name: "Paper Lobby" })).toBeVisible();
    await expect(page.getByText("Created in Halvo")).toBeVisible();
  });

  // Task: TASK-0595 AC-02
  test("updates the selected eggs and shows a result for each", async ({ page }) => {
    await page.goto(LIST);
    await expect(page.locator("[data-egg-updates]")).toContainText(
      "Updates are available for 5 eggs",
    );
    await expect(page.locator("[data-fact=updates]")).toContainText("5");
    // A checkbox stands above the stretched link of its row.
    await page.getByRole("checkbox", { name: "Select Paper for the update" }).click();
    await expect(page).toHaveURL(/\/admin\/eggs(\?|$)/);
    await expect(page.locator("[data-bulk-bar]")).toContainText("1 egg selected");
    await page.getByRole("button", { name: "Select all with an update" }).focus();
    await page.keyboard.press("Enter");
    await page.getByRole("button", { name: "Update 5 eggs" }).focus();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("alertdialog", { name: "Update 5 eggs?" });
    await dialog.getByRole("button", { name: "Update" }).focus();
    await page.keyboard.press("Enter");
    await expect(dialog.locator("[data-egg-update-progress]")).toHaveText(/^[1-4] of 5 eggs done$/);

    const results = page.locator("[data-egg-update-results]");
    await expect(results.getByRole("heading", { name: "Results of the update" })).toBeFocused();
    await expect(results.locator("[data-egg-update-summary]")).toHaveText(
      "2 updated, 1 already up to date, 1 to review, 1 not updated.",
    );
    await expect(results.locator("li")).toHaveCount(5);
    await expect(page.locator("[data-bulk-bar]")).toHaveCount(0);
    // What was updated or equal has no marker any more; the other two keep it.
    await expect(page.locator("[data-egg-updates]")).toContainText(
      "Updates are available for 2 eggs",
    );

    // The egg that needs a decision goes through the import preview.
    await results.getByRole("button", { name: /^Review update: / }).click();
    await expect(page.locator("[data-shell-mode=preview]")).toBeVisible();
    await expect(
      page.getByText("Shell mode (before: Argument list, without a shell)"),
    ).toBeVisible();
  });

  // Task: TASK-0595 AC-02
  test("offers no update while the panel reports none", async ({ page }) => {
    await page.goto(LIST_WITHOUT);
    await expect(page.locator("li[data-egg]").first()).toBeVisible();
    await expect(page.locator("[data-egg-update]")).toHaveCount(0);
    await expect(page.locator("[data-egg-updates]")).toHaveCount(0);
    await expect(page.locator("[data-fact=updates]")).toHaveCount(0);
    await expect(page.locator("li[data-egg]").getByRole("checkbox")).toHaveCount(0);
  });

  // Task: TASK-0595, SPEC-0002 D63: the mode of a saved egg, from the keyboard.
  test("switches a saved egg to shell mode and back", async ({ page }) => {
    await page.goto(EGG);
    await page.getByRole("tab", { name: "Startup and images" }).click();
    await page.getByRole("radio", { name: "Argument list, without a shell" }).focus();
    await page.keyboard.press("ArrowUp");
    await expect(page.getByRole("radio", { name: "Shell mode" })).toBeChecked();
    await expect(page.locator("[data-shell-mode=draft]")).toBeVisible();
    const line = page.getByLabel("Startup line").first();
    await expect(line).toHaveValue(/^java /);
    const save = page.getByRole("button", { name: "Save changes" });
    await save.focus();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("alertdialog", { name: "Change how this egg starts?" });
    await expect(dialog).toContainText("from their next start on");
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(save).toBeFocused();
    await page.keyboard.press("Enter");
    await dialog.getByRole("button", { name: "Save changes" }).focus();
    await page.keyboard.press("Enter");
    await expect(page.getByText(/^Saved as version/)).toBeVisible();
    await page.reload();
    await page.getByRole("tab", { name: "Startup and images" }).click();
    await expect(page.locator("[data-shell-mode=egg]")).toBeVisible();
    const saved = await line.inputValue();
    await page.getByRole("radio", { name: "Argument list, without a shell" }).check();
    await expect(page.getByLabel("Program").first()).toHaveValue(saved);
  });

  // Task: TASK-0595: the panel refuses the whole change and names a server.
  test("says which server keeps the egg from shell mode", async ({ page }) => {
    await page.goto(EGG);
    await page.getByLabel("Name", { exact: true }).fill("Paper on an old node");
    await page.getByRole("tab", { name: "Install" }).click();
    await page.getByLabel("File system of the installer").selectOption("Writable");
    await page.getByRole("button", { name: "Save changes" }).click();
    const dialog = page.getByRole("alertdialog", { name: "Change the installer of this egg?" });
    await dialog.getByRole("button", { name: "Save changes" }).click();
    await expect(dialog).toBeHidden();
    const alert = page.getByRole("alert").filter({ hasText: "Nothing was saved." });
    await expect(alert.getByRole("link")).toHaveAttribute("href", /^\/admin\/servers\/srv_/);
    await expect(alert.getByRole("link")).not.toHaveText(/^srv_/);
    await expect(page.getByLabel("File system of the installer")).toHaveValue("writable");
  });

  // Task: TASK-0595
  test("turns shell mode on only with the confirmed preview", async ({ page }) => {
    await openShellPreview(page, "en");
    await page.getByText("What shell mode changes").focus();
    await page.keyboard.press("Enter");
    await expect(page.getByText(/never become part of the line/)).toBeVisible();
    await expect(page.getByRole("button", { name: "Save egg" })).toHaveAccessibleDescription(
      /Confirming saves the egg in shell mode/,
    );
    await page.getByRole("button", { name: "Save egg" }).focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("heading", { level: 1, name: "Paper (shell)" })).toBeVisible();
    await page.getByRole("tab", { name: "Startup and images" }).click();
    await expect(page.locator("[data-shell-mode=egg]")).toBeVisible();
    const line = page.getByLabel("Startup line");
    const before = await line.inputValue();
    await page.getByRole("tab", { name: "General" }).click();
    await page.getByLabel("Author").fill("eggs@example.com");
    await page.getByRole("button", { name: "Save changes" }).click();
    await expect(page.getByText(/^Saved as version/)).toBeVisible();

    // The saved egg still has its mode and its line.
    await page.reload();
    await page.getByRole("tab", { name: "Startup and images" }).click();
    await expect(line).toHaveValue(before);
    await page.getByRole("tab", { name: "Install" }).click();
    await expect(page.getByLabel("File system of the installer")).toHaveValue("writable");
  });
});

const STATES = [
  {
    name: "list-updates",
    path: LIST,
    ready: async (page: Page) => {
      await page.getByRole("button", { name: "Alle mit Update auswählen" }).click();
      await expect(page.locator("[data-bulk-bar]")).toBeVisible();
    },
  },
  {
    name: "list-confirm",
    path: LIST,
    ready: async (page: Page) => {
      await page.getByRole("button", { name: "Alle mit Update auswählen" }).click();
      await page.getByRole("button", { name: "5 Eggs aktualisieren" }).click();
      await expect(page.getByRole("alertdialog")).toBeVisible();
    },
  },
  {
    name: "list-results",
    path: LIST,
    ready: async (page: Page) => {
      await page.getByRole("button", { name: "Alle mit Update auswählen" }).click();
      await page.getByRole("button", { name: "5 Eggs aktualisieren" }).click();
      await page
        .getByRole("alertdialog")
        .getByRole("button", { name: "Aktualisieren", exact: true })
        .click();
      await expect(page.locator("[data-egg-update-results]")).toBeVisible();
      await expect(page.getByRole("alertdialog")).toBeHidden();
    },
  },
  {
    name: "egg-page",
    path: EGG,
    ready: async (page: Page) => {
      await expect(page.locator("[data-egg-update]")).toBeVisible();
    },
  },
  {
    name: "list-progress",
    path: LIST,
    ready: async (page: Page) => {
      // The third request never gets an answer, so the dialog stays as it is.
      let calls = 0;
      await page.exposeFunction("nextCall", () => (calls += 1));
      await page.evaluate(() => {
        const real = window.fetch;
        window.fetch = async (input, init) => {
          const url = input instanceof Request ? input.url : String(input);
          if (url.endsWith("/egg-updates")) {
            const { nextCall } = window as unknown as { nextCall: () => Promise<number> };
            if ((await nextCall()) > 2) return new Promise<Response>(() => {});
          }
          return real(input, init);
        };
      });
      await page.getByRole("button", { name: "Alle mit Update auswählen" }).click();
      await page.getByRole("button", { name: "5 Eggs aktualisieren" }).click();
      const dialog = page.getByRole("alertdialog");
      await dialog.getByRole("button", { name: "Aktualisieren", exact: true }).click();
      await expect(dialog.getByText("2 von 5 Eggs erledigt")).toBeVisible();
    },
  },
  {
    name: "egg-shell-draft",
    path: EGG,
    ready: async (page: Page) => {
      await page.getByRole("tab", { name: /^Start & Images/ }).click();
      await page.getByRole("radio", { name: "Shell-Modus" }).check();
      await expect(page.getByLabel("Startzeile").first()).toBeVisible();
    },
  },
  {
    name: "egg-shell-confirm",
    path: EGG,
    ready: async (page: Page) => {
      await page.getByRole("tab", { name: /^Start & Images/ }).click();
      await page.getByRole("radio", { name: "Shell-Modus" }).check();
      await page.getByRole("tab", { name: /^Install/ }).click();
      await page.getByLabel("Dateisystem des Installers").selectOption("writable");
      await page.getByRole("button", { name: "Änderungen speichern" }).click();
      await expect(page.getByRole("alertdialog")).toBeVisible();
    },
  },
  {
    name: "egg-shell-refused",
    path: EGG,
    ready: async (page: Page) => {
      await page.getByLabel("Name", { exact: true }).fill("Paper on an old node");
      await page.getByRole("tab", { name: /^Install/ }).click();
      await page.getByLabel("Dateisystem des Installers").selectOption("writable");
      await page.getByRole("button", { name: "Änderungen speichern" }).click();
      const dialog = page.getByRole("alertdialog");
      await dialog.getByRole("button", { name: "Änderungen speichern" }).click();
      await expect(dialog).toBeHidden();
      await expect(page.getByText("Es wurde nichts gespeichert.")).toBeVisible();
    },
  },
  {
    name: "export",
    path: EGG,
    ready: async (page: Page) => {
      await page.getByRole("button", { name: "Exportieren" }).click();
      await page.getByRole("radio", { name: "Pterodactyl" }).check();
      await expect(page.locator("[data-export-lossy]")).toBeVisible();
    },
  },
  {
    name: "export-url-warning",
    path: EGG,
    ready: async (page: Page) => {
      await page.getByRole("button", { name: "Exportieren" }).click();
      await expect(page.locator("[data-export-url-warning]")).toBeVisible();
      await expect(page.getByRole("dialog")).not.toContainText("token=");
    },
  },
  {
    name: "duplicate",
    path: EGG,
    ready: async (page: Page) => {
      await page.getByRole("button", { name: "Duplizieren" }).click();
      const name = page.getByLabel("Name der Kopie");
      await name.fill("");
      await name.press("Enter");
      await expect(name).toHaveAttribute("aria-invalid", "true");
    },
  },
  {
    name: "import-shell",
    path: IMPORT,
    ready: async (page: Page) => {
      await openShellPreview(page, "de");
      await page.getByText("Was der Shell-Modus ändert").click();
    },
  },
  {
    name: "import-shell-edit",
    path: IMPORT,
    ready: async (page: Page) => {
      await openShellPreview(page, "de");
      await page.getByRole("button", { name: "Vor dem Speichern bearbeiten" }).click();
      await page.getByRole("tab", { name: /^Start & Images/ }).click();
      await expect(page.getByLabel("Startzeile")).toBeVisible();
    },
  },
] as const;

test.describe("reflow at 320 CSS px in German", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });
  for (const state of STATES) {
    test(`no horizontal scroll: ${state.name}`, async ({ page }) => {
      await page.goto(state.path);
      await state.ready(page);
      await waitForAnimations(page);
      await expectNoHorizontalScroll(page);
      const cut = await page
        .locator(
          "[role=dialog], [role=alertdialog], [data-bulk-bar], main section, main li[data-egg]",
        )
        .evaluateAll((boxes) =>
          boxes.filter((box) => box.scrollWidth > box.clientWidth + 1).map((box) => box.className),
        );
      expect(cut).toEqual([]);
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
