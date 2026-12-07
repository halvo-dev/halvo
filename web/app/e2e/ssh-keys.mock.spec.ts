// SPEC-0009 AC-15 (TASK-0153): the SSH key page and the key-only SFTP switch
// in the mock build — add (with the sudo dialog), the parser error, a
// duplicate and removal with the keyboard only; the switch with the keyboard;
// axe in light and dark for every state; reflow at 320 CSS px with long
// German text; the pasted key line never lands in browser storage (T-B07).
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { MOCK_PASSWORD, RETRIED_ERROR_TIMEOUT } from "./helpers";

/** Public-key fixtures of src/mocks/ssh-keys.ts (no private keys exist). */
const ED25519 =
  "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIBgqvOaOEoDY4XIWk/M3tdBgIjwgajv2/3UU+9pBteJk build@ci";
const ED25519_FINGERPRINT = "SHA256:4NvO+qfIx/G4Z7l9DJ+rg8AB8c0Axk1DNWMrsXdzki4";
const RSA_1024 =
  "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAAAgQCkoXunDFN4yx8wPxdpOY+bPD6z36yH37a8RpVt+/Fp2p9Soil7ASUIVIFgqId1Y6EwhQepxFPI8R0xlwZWrZOPhjAW69T/iWZw/1fCkA6Lx/LuJ6TvwyrPSYwGjR9XpHXY7pCWvvNUIi6eqhhgsJLWHDhHu/FQNUGF5KRD647CRQ== old@box";

async function storedText(page: Page): Promise<string> {
  return page.evaluate(() => JSON.stringify({ ...window.sessionStorage, ...window.localStorage }));
}

async function confirmSudoWithPassword(
  page: Page,
  labels = { title: "Confirm it is you", password: "Password" },
) {
  const dialog = page.getByRole("dialog", { name: labels.title });
  await expect(dialog).toBeVisible();
  const password = dialog
    .getByLabel(labels.password, { exact: true })
    .and(page.locator("input[type=password]"));
  await password.focus();
  await page.keyboard.type(MOCK_PASSWORD);
  await page.keyboard.press("Enter");
  await expect(dialog).toBeHidden();
}

/** Types into the focused field like a paste (one input event, no key-by-key typing). */
async function pasteInto(page: Page, label: string, text: string) {
  const field = page.getByLabel(label, { exact: true });
  await field.focus();
  await page.keyboard.press("ControlOrMeta+A");
  await page.keyboard.press("Delete");
  await page.keyboard.insertText(text);
}

// AC: SPEC-0009 AC-15
test("an SSH key with the keyboard only: add after sudo, refuse a duplicate and a short RSA key, remove", async ({
  page,
}) => {
  await page.goto("/account/ssh-keys?mock=empty");
  await expect(page.getByText(/You have no SSH keys yet/)).toBeVisible();
  const add = page.getByRole("button", { name: "Add SSH key" });
  await add.focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: "Add an SSH key" })).toBeFocused();

  await pasteInto(page, "Public key", ED25519);
  await page.keyboard.press("Tab");
  // The comment of the line is the suggested name.
  await expect(page.getByLabel("Name", { exact: true })).toBeFocused();
  await expect(page.getByLabel("Name", { exact: true })).toHaveValue("build@ci");
  await page.keyboard.press("Enter");
  await confirmSudoWithPassword(page);
  await expect(page.getByText("The SSH key “build@ci” was added.")).toBeVisible();
  const list = page.getByRole("table", { name: "SSH keys" });
  await expect(list).toContainText(ED25519_FINGERPRINT);
  await expect(list).toContainText("Ed25519");
  await expect(add).toBeFocused();
  const keyBody = ED25519.split(" ")[1] ?? "";
  expect(await storedText(page)).not.toContain(keyBody);

  // The same key again: refused by fingerprint (D21).
  await page.keyboard.press("Enter");
  await pasteInto(page, "Public key", ED25519);
  await page.keyboard.press("Tab");
  await page.keyboard.press("Enter");
  await expect(page.getByText("You have already added this key.")).toBeVisible();
  await expect(page.getByLabel("Public key", { exact: true })).toBeFocused();

  // A 1024-bit RSA key: the panel's parser error is shown with the field.
  await pasteInto(page, "Public key", RSA_1024);
  await page.getByLabel("Name", { exact: true }).focus();
  await page.keyboard.insertText(" alt");
  await page.keyboard.press("Enter");
  await expect(page.getByText(/The panel could not read the key/)).toBeVisible();
  await expect(
    page.getByText("ssh: RSA key has 1024 bits, 2048 to 16384 are accepted"),
  ).toBeVisible();
  await expect(page.getByLabel("Public key", { exact: true })).toBeFocused();
  await page.getByRole("button", { name: "Cancel" }).focus();
  await page.keyboard.press("Enter");
  await expect(add).toBeFocused();

  // Remove: the confirmation names the revocation (D72); Escape first keeps the key.
  const remove = page.getByRole("button", { name: "Remove SSH key build@ci" });
  await remove.focus();
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("alertdialog", { name: "Remove the SSH key “build@ci”?" });
  await expect(dialog).toContainText("every other session of your account must sign in again");
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();
  await expect(remove).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(dialog).toBeVisible();
  await dialog.getByRole("button", { name: "Remove key" }).focus();
  await page.keyboard.press("Enter");
  await expect(page.getByText("The SSH key “build@ci” was removed.")).toBeVisible();
  await expect(page.getByText(/You have no SSH keys yet/)).toBeVisible();
  await expect(add).toBeFocused();
});

// AC: SPEC-0009 AC-15
test("key-only SFTP with the keyboard: the switch saves at once and survives a reload", async ({
  page,
}) => {
  await page.goto("/account/ssh-keys?mock=empty");
  const toggle = page.getByRole("switch", { name: "Allow sign-in with my password" });
  await expect(toggle).toBeChecked();
  await toggle.focus();
  // Off, on, off again: the switch keeps the focus through every save (no refocusing).
  await page.keyboard.press("Space");
  await expect(page.getByText("SFTP now accepts only your SSH keys.")).toBeVisible();
  await expect(toggle).not.toBeChecked();
  await expect(toggle).toBeFocused();
  await expect(page.getByText("You cannot sign in to SFTP")).toBeVisible();
  await page.keyboard.press("Space");
  await expect(page.getByText("SFTP accepts your password and your SSH keys again.")).toBeVisible();
  await expect(toggle).toBeChecked();
  await expect(toggle).toBeFocused();
  await page.keyboard.press("Space");
  await expect(page.getByText("SFTP now accepts only your SSH keys.")).toBeVisible();
  await expect(toggle).toBeFocused();
  // A fresh load without ?mock= keeps the mock state.
  await page.goto("/account/ssh-keys");
  await expect(toggle).not.toBeChecked();
});

/** mock=servers has a TOTP factor and two keys; removing both leaves the call to action. */
async function secondFactorWithoutKeys(
  page: Page,
  sudoLabels?: { title: string; password: string },
) {
  await page.goto("/account/ssh-keys?mock=servers");
  const removeButtons = page.getByRole("button", {
    name: /^(Remove SSH key|SSH-Schlüssel .* entfernen)/,
  });
  await expect(removeButtons).toHaveCount(2);
  for (let index = 0; index < 2; index += 1) {
    await removeButtons.first().click();
    if (index === 0) await confirmSudoWithPassword(page, sudoLabels);
    const dialog = page.getByRole("alertdialog");
    await dialog.getByRole("button").last().click();
    await expect(dialog).toBeHidden();
  }
  await expect(removeButtons).toHaveCount(0);
}

// AC: SPEC-0009 AC-15
test("second factor without a key: the call to action opens the add form", async ({ page }) => {
  await secondFactorWithoutKeys(page);
  await expect(page.getByText("SFTP works only with SSH keys for your account")).toBeVisible();
  await expect(page.getByText("Add an SSH key to use SFTP.")).toBeVisible();
  await expect(page.getByText("You cannot sign in to SFTP")).toHaveCount(0);
  await expect(
    page.getByRole("switch", { name: "Allow sign-in with my password" }),
  ).toHaveAccessibleDescription("No effect for your account: SFTP accepts only your SSH keys.");
  const cta = page.getByRole("button", { name: "Add SSH key" }).last();
  await cta.focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: "Add an SSH key" })).toBeFocused();
});

interface State {
  name: string;
  open: (page: Page) => Promise<void>;
}

const states: State[] = [
  {
    name: "/account/ssh-keys filled",
    open: async (page) => {
      await page.goto("/account/ssh-keys?mock=servers");
      await expect(page.getByText(/Arbeitsrechner im Büro/)).toBeVisible();
    },
  },
  {
    name: "/account/ssh-keys empty",
    open: async (page) => {
      await page.goto("/account/ssh-keys?mock=empty");
      await expect(page.getByText(/You have no SSH keys yet/)).toBeVisible();
    },
  },
  {
    name: "/account/ssh-keys loading",
    open: async (page) => {
      await page.goto("/account/ssh-keys?mock=loading");
      await expect(page.getByText("Loading your SSH keys…")).toBeAttached();
    },
  },
  {
    name: "/account/ssh-keys error",
    open: async (page) => {
      await page.goto("/account/ssh-keys?mock=error");
      await expect(page.getByText("Your SSH keys could not be loaded")).toBeVisible({
        timeout: RETRIED_ERROR_TIMEOUT,
      });
    },
  },
  {
    name: "the add form with the parser error",
    open: async (page) => {
      await page.goto("/account/ssh-keys?mock=servers");
      await page.getByRole("button", { name: "Add SSH key" }).click();
      await page.getByLabel("Public key", { exact: true }).fill(RSA_1024);
      await page.getByLabel("Name", { exact: true }).fill("Alt");
      await page.getByRole("button", { name: "Add key" }).click();
      await confirmSudoWithPassword(page);
      await expect(page.getByText(/1024 bits/)).toBeVisible();
    },
  },
  {
    name: "the add form with field errors",
    open: async (page) => {
      await page.goto("/account/ssh-keys?mock=empty");
      await page.getByRole("button", { name: "Add SSH key" }).click();
      await page.getByRole("button", { name: "Add key" }).click();
      await expect(page.getByLabel("Public key", { exact: true })).toHaveAttribute(
        "aria-invalid",
        "true",
      );
    },
  },
  {
    name: "the remove dialog",
    open: async (page) => {
      await page.goto("/account/ssh-keys?mock=servers");
      await page.getByRole("button", { name: "Remove SSH key CI" }).click();
      await confirmSudoWithPassword(page);
      await expect(page.getByRole("alertdialog")).toBeVisible();
    },
  },
  {
    name: "second factor without a key",
    open: async (page) => {
      await secondFactorWithoutKeys(page);
      await expect(page.getByText("Add an SSH key to use SFTP.")).toBeVisible();
    },
  },
  {
    name: "key-only without a key",
    open: async (page) => {
      await page.goto("/account/ssh-keys?mock=empty");
      await page.getByRole("switch", { name: "Allow sign-in with my password" }).click();
      await expect(page.getByText("You cannot sign in to SFTP")).toBeVisible();
    },
  },
];

for (const colorScheme of ["light", "dark"] as const) {
  for (const state of states) {
    // AC: SPEC-0009 AC-15
    test(`axe: ${state.name} (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await state.open(page);
      await expectNoAxeViolations(page);
    });
  }
}

test.describe("reflow at 320 CSS px with long German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  const pages: [string, (page: Page) => Promise<void>][] = [
    [
      "/account/ssh-keys filled",
      async (page) => {
        await page.goto("/account/ssh-keys?mock=servers");
        await expect(page.getByText(/Arbeitsrechner im Büro/)).toBeVisible();
        await expect(page.getByText(/Mit einem SSH-Schlüssel melden Sie sich/)).toBeVisible();
      },
    ],
    [
      "the add form with the parser error",
      async (page) => {
        await page.goto("/account/ssh-keys?mock=servers");
        await page.getByRole("button", { name: "SSH-Schlüssel hinzufügen" }).click();
        await page.getByLabel("Öffentlicher Schlüssel", { exact: true }).fill(RSA_1024);
        await page.getByLabel("Name", { exact: true }).fill("Alter Schlüssel vom Büro-Rechner");
        await page.getByRole("button", { name: "Schlüssel hinzufügen" }).click();
        await confirmSudoWithPassword(page, {
          title: "Bestätigen Sie, dass Sie es sind",
          password: "Passwort",
        });
        await expect(page.getByText(/Das Panel konnte den Schlüssel nicht lesen/)).toBeVisible();
      },
    ],
    [
      "the remove dialog",
      async (page) => {
        await page.goto("/account/ssh-keys?mock=servers");
        await page.getByRole("button", { name: "SSH-Schlüssel CI entfernen" }).click();
        await confirmSudoWithPassword(page, {
          title: "Bestätigen Sie, dass Sie es sind",
          password: "Passwort",
        });
        await expect(page.getByRole("alertdialog")).toBeVisible();
      },
    ],
    [
      "second factor without a key",
      async (page) => {
        await secondFactorWithoutKeys(page, {
          title: "Bestätigen Sie, dass Sie es sind",
          password: "Passwort",
        });
        await expect(
          page.getByText("Fügen Sie einen SSH-Schlüssel hinzu, um SFTP zu nutzen."),
        ).toBeVisible();
      },
    ],
    [
      "key-only without a key",
      async (page) => {
        await page.goto("/account/ssh-keys?mock=empty");
        await page.getByRole("switch", { name: "Anmeldung mit meinem Passwort erlauben" }).click();
        await expect(page.getByText("Sie können sich nicht bei SFTP anmelden")).toBeVisible();
      },
    ],
  ];

  for (const [name, ready] of pages) {
    // AC: SPEC-0009 AC-15
    test(`${name} does not scroll horizontally`, async ({ page }) => {
      await ready(page);
      await expect(page.locator("main h1").first()).toBeVisible();
      await expectNoHorizontalScroll(page);
      for (const dialog of await page.getByRole("dialog").all()) {
        expect(
          await dialog.evaluate((element) => element.scrollWidth - element.clientWidth),
        ).toBeLessThanOrEqual(0);
      }
      for (const dialog of await page.getByRole("alertdialog").all()) {
        expect(
          await dialog.evaluate((element) => element.scrollWidth - element.clientWidth),
        ).toBeLessThanOrEqual(0);
      }
    });
  }
});
