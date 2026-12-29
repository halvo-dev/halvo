// WCAG 2.4.3: a dialog that hides while the sudo dialog asks again (the window
// ended meanwhile) never takes or loses the focus, also when the answer is there
// before the hidden dialog has faded out. The exit animation is stretched here,
// so that every answer is that quick. By keyboard only.
import { expect, type Page, test } from "@playwright/test";
import { MOCK_PASSWORD } from "./helpers";

interface Case {
  name: string;
  path: string;
  opener: string;
  dialog: string;
  /** Fills the open dialog and leaves the focus where Enter sends it. */
  fill: (page: Page) => Promise<void>;
  /** The request of the dialog; its first answer is `sudo_required`. */
  method: string;
  url: string;
  /** What the dialog says when the panel refuses the second request, too. */
  refusal: RegExp;
  /** The button that has the focus after a success; left out if the page changes. */
  after?: string;
}

const CASES: Case[] = [
  {
    name: "a confirmation",
    path: "/account/api-keys?mock=servers",
    opener: "Delete API key Monitoring",
    dialog: "Delete the API key “Monitoring”?",
    fill: (page) => page.getByRole("button", { name: "Delete key" }).focus(),
    method: "DELETE",
    url: "/api/client/account/api-keys/",
    refusal: /./,
    after: "Delete API key Backup-Automatisierung",
  },
  {
    name: "moving a backup repository",
    path: "/admin/backups?mock=servers",
    opener: "Move to another node: ",
    dialog: "Move the backup repository",
    fill: (page) => page.getByRole("button", { name: "Move repository" }).focus(),
    method: "POST",
    url: "/api/application/backup-repositories/",
    refusal: /^The repository cannot be moved/,
    after: "Move to another node: ",
  },
  {
    name: "deleting the account",
    path: "/account?mock=servers",
    opener: "Delete account…",
    dialog: "Delete your account permanently?",
    fill: async (page) => {
      const dialog = page.getByRole("alertdialog");
      await dialog.locator("input[type=password]").fill(MOCK_PASSWORD);
      await dialog.locator("input[name=confirmation]").fill("admin");
    },
    method: "DELETE",
    url: "/api/client/account",
    refusal: /./,
  },
];

const sudoDialog = (page: Page) => page.getByRole("dialog", { name: "Confirm it is you" });

async function confirmSudo(page: Page) {
  await expect(sudoDialog(page).locator("input[type=password]")).toBeFocused();
  await page.keyboard.insertText(MOCK_PASSWORD);
  await page.keyboard.press("Enter");
}

/** The panel answers the dialog's requests with these codes, in this order. */
async function answer(page: Page, { method, url }: Case, codes: [string, number][]) {
  await page.addInitScript(
    ({ method, url, codes }) => {
      const original = window.fetch.bind(window);
      window.fetch = async (input, init) => {
        const request = new Request(input, init);
        const asked = new URL(request.url).pathname.startsWith(url) && request.method === method;
        const next = asked ? codes.shift() : undefined;
        if (next === undefined) return original(request);
        const [code, status] = next;
        return new Response(JSON.stringify({ type: "about:blank", title: "", code, status }), {
          status,
          headers: {
            "Content-Type": status < 400 ? "application/json" : "application/problem+json",
          },
        });
      };
    },
    { method, url, codes },
  );
}

/** Up to the sudo dialog that asks for the second time, above the fading dialog. */
async function askAgain(page: Page, { path, opener, dialog, fill }: Case) {
  await page.goto(path);
  await page.evaluate(() => {
    const sheet = new CSSStyleSheet();
    sheet.replaceSync("[data-slot$=dialog-content][data-closed]{animation-duration:2s!important}");
    document.adoptedStyleSheets.push(sheet);
  });
  await page.getByRole("button", { name: opener }).first().focus();
  await page.keyboard.press("Enter");
  await expect(sudoDialog(page).or(page.getByRole("heading", { name: dialog }))).toBeVisible();
  if (await sudoDialog(page).isVisible()) await confirmSudo(page);
  await expect(page.getByRole("heading", { name: dialog })).toBeVisible();
  await fill(page);
  await page.keyboard.press("Enter");
  await expect(sudoDialog(page).locator("input[type=password]")).toBeFocused();
}

for (const entry of CASES) {
  test.describe(entry.name, () => {
    const opener = (page: Page) => page.getByRole("button", { name: entry.opener }).first();

    test("the sudo dialog keeps the focus when the other one is gone", async ({ page }) => {
      await answer(page, entry, [["sudo_required", 403]]);
      await askAgain(page, entry);
      await expect(page.locator("[data-slot$=dialog-content]")).toHaveCount(1);
      await expect(sudoDialog(page).locator("input[type=password]")).toBeFocused();
    });

    test("sudo cancelled: back to the button", async ({ page }) => {
      await answer(page, entry, [["sudo_required", 403]]);
      await askAgain(page, entry);
      await page.keyboard.press("Escape");
      await expect(page.locator("[data-slot$=dialog-content]")).toHaveCount(0);
      await expect(opener(page)).toBeFocused();
    });

    test("sudo cancelled when the other one is gone: back to the button", async ({ page }) => {
      await answer(page, entry, [["sudo_required", 403]]);
      await askAgain(page, entry);
      await expect(page.locator("[data-slot$=dialog-content]")).toHaveCount(1);
      await page.keyboard.press("Escape");
      await expect(page.locator("[data-slot$=dialog-content]")).toHaveCount(0);
      await expect(opener(page)).toBeFocused();
    });

    test("sudo confirmed, then refused: stays in the dialog", async ({ page }) => {
      await answer(page, entry, [
        ["sudo_required", 403],
        ["conflict", 409],
      ]);
      await askAgain(page, entry);
      await confirmSudo(page);
      const dialog = page.getByRole("dialog").or(page.getByRole("alertdialog"));
      await expect(dialog.getByRole("alert").filter({ hasText: entry.refusal })).toBeVisible();
      await expect(dialog.locator(":focus")).toHaveCount(1);
    });

    const { after } = entry;
    if (after === undefined) return;
    test("sudo confirmed: on to the next button", async ({ page }) => {
      await answer(page, entry, [
        ["sudo_required", 403],
        ["", 200],
      ]);
      await askAgain(page, entry);
      await confirmSudo(page);
      await expect(page.locator("[data-slot$=dialog-content]")).toHaveCount(0);
      await expect(page.getByRole("button", { name: after }).first()).toBeFocused();
    });
  });
}
