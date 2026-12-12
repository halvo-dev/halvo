// SPEC-0009 AC-15 (TASK-0088): login with a second factor, the first-factor
// setup, passkeys through Chromium's virtual authenticator (RP ID localhost),
// the sudo dialog, API keys shown once, the recovery link and the admin pages
// in the mock build — keyboard only where it matters, axe in light and dark,
// reflow at 320 CSS px with long German text.
import { type CDPSession, expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { MOCK_PASSWORD, RETRIED_ERROR_TIMEOUT } from "./helpers";

/** Fixtures of src/mocks/auth-account.ts (not credentials). */
const TOTP_CODE = "123456";
const RECOVERY_TICKET = "mock-recovery-ticket-0123456789abcdefghijklmnopqrst";
const NEW_PASSWORD = "a brand new passphrase for the panel";

async function tabTo(page: Page, target: ReturnType<Page["getByRole"]>) {
  for (let step = 0; step < 40; step += 1) {
    if (await target.evaluate((element) => element === document.activeElement)) return;
    await page.keyboard.press("Tab");
  }
  await expect(target).toBeFocused();
}

async function storedText(page: Page): Promise<string> {
  return page.evaluate(() => JSON.stringify({ ...window.sessionStorage, ...window.localStorage }));
}

async function signInWithPassword(page: Page) {
  await page.getByLabel("Username or email address").fill("admin");
  await page.getByLabel("Password").fill(MOCK_PASSWORD);
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
}

async function addVirtualAuthenticator(page: Page): Promise<CDPSession> {
  const client = await page.context().newCDPSession(page);
  await client.send("WebAuthn.enable");
  await client.send("WebAuthn.addVirtualAuthenticator", {
    options: {
      protocol: "ctap2",
      transport: "internal",
      hasResidentKey: true,
      hasUserVerification: true,
      isUserVerified: true,
      automaticPresenceSimulation: true,
    },
  });
  return client;
}

async function confirmSudoWithPassword(
  page: Page,
  labels: { title: string; password: string } = {
    title: "Confirm it is you",
    password: "Password",
  },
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

// AC: SPEC-0009 AC-15
test("the second step with the keyboard only: TOTP after a correct password", async ({ page }) => {
  await page.goto("/login?mock=mfa");
  await tabTo(page, page.getByLabel("Username or email address"));
  await page.keyboard.type("admin");
  await page.keyboard.press("Tab");
  await page.keyboard.type(MOCK_PASSWORD);
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(/\/login\/mfa$/);
  const code = page.getByLabel("6-digit code");
  await tabTo(page, code);
  await page.keyboard.type("111111");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("alert")).toHaveText("The code is not correct.");
  await expect(code).toBeFocused();
  await page.keyboard.type(TOTP_CODE);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { level: 1, name: "Servers" })).toBeVisible();
});

// AC: SPEC-0009 AC-15
test("the second step with an emailed code", async ({ page }) => {
  await page.goto("/login?mock=mfa");
  await signInWithPassword(page);
  const email = page.getByLabel("Code by email");
  await email.focus();
  await page.keyboard.press("Space");
  await page.getByRole("button", { name: "Send code by email" }).press("Enter");
  const code = page.getByLabel("8-digit code from the email");
  await expect(code).toBeFocused();
  await page.keyboard.type("12345678");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { level: 1, name: "Servers" })).toBeVisible();
});

// AC: SPEC-0009 AC-15
test("the first-factor setup under enforcement shows the recovery codes once", async ({ page }) => {
  await page.goto("/login?mock=mfa-setup");
  await signInWithPassword(page);
  await expect(page).toHaveURL(/\/login\/setup$/);
  await page.getByRole("button", { name: "Use an authenticator app" }).press("Enter");
  await expect(page.getByRole("img", { name: "QR code for your authenticator app" })).toBeVisible();
  const secret = (await page.locator("p[translate=no]").first().textContent()) ?? "";
  const code = page.getByLabel("Code from the app");
  await code.focus();
  await page.keyboard.type(TOTP_CODE);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: "Your recovery codes" })).toBeFocused();
  const codes = await page
    .getByRole("list", { name: "Recovery codes" })
    .getByRole("listitem")
    .allTextContents();
  expect(codes).toHaveLength(10);
  const stored = await storedText(page);
  for (const value of [...codes, secret.replaceAll(" ", "")]) expect(stored).not.toContain(value);
  await page.getByRole("button", { name: "I have stored the codes, continue" }).press("Enter");
  await expect(page.getByRole("heading", { level: 1, name: "Servers" })).toBeVisible();
});

// AC: SPEC-0009 AC-15
test("a passkey: add it in sudo mode, sign out, sign in without a password", async ({ page }) => {
  await addVirtualAuthenticator(page);
  await page.goto("/account/security?mock=empty");
  await expect(page.getByRole("heading", { level: 1, name: "Account security" })).toBeVisible();
  await page.getByRole("button", { name: "Add passkey" }).press("Enter");
  await confirmSudoWithPassword(page);
  const dialog = page.getByRole("dialog", { name: "Add a passkey" });
  await expect(dialog).toBeVisible();
  const name = dialog.getByLabel("Name of the passkey");
  await name.fill("Virtueller Schlüssel");
  await name.press("Enter");
  await expect(page.getByText("The passkey “Virtueller Schlüssel” was added.")).toBeVisible();
  // The first factor brings the recovery codes (D3).
  await expect(page.getByRole("heading", { name: "Your recovery codes" })).toBeVisible();
  await page.getByRole("button", { name: "I have stored the codes" }).click();
  await expect(page.getByRole("list", { name: "Passkeys" })).toContainText("Virtueller Schlüssel");

  await page.getByRole("button", { name: "User menu" }).click();
  await page.getByRole("menuitem", { name: "Sign out" }).click();
  await expect(page).toHaveURL(/\/login/);
  await page.getByRole("button", { name: "Sign in with a passkey" }).press("Enter");
  await expect(page.getByRole("heading", { level: 1, name: "Servers" })).toBeVisible();
});

// AC: SPEC-0009 AC-15
test("an API key is shown once and never stored in the browser", async ({ page }) => {
  await page.goto("/account/api-keys?mock=servers");
  await page.getByRole("button", { name: "New API key" }).press("Enter");
  await expect(page.getByRole("heading", { name: "New API key" })).toBeFocused();
  await page.getByLabel("Description").fill("CI-Pipeline");
  await page.getByRole("button", { name: "Create key" }).press("Enter");
  await confirmSudoWithPassword(page);
  const field = page.getByLabel("API key “CI-Pipeline”");
  await expect(field).toHaveValue(/^halvo_k_[a-z2-7]{32}_[a-z2-7]{7}$/);
  const secret = await field.inputValue();
  expect(await storedText(page)).not.toContain(secret);
  await page.getByRole("button", { name: "I have stored the key" }).press("Enter");
  await expect(page.getByRole("heading", { name: "Your new API key" })).toHaveCount(0);
  // WCAG 2.4.3: the focus returns to the button that opened the form, not to the page.
  await expect(page.getByRole("button", { name: "New API key" })).toBeFocused();
  // A fresh load without ?mock= keeps the mock state (a reload would reset it).
  await page.goto("/account/api-keys");
  await expect(page.getByText("CI-Pipeline")).toBeVisible();
  expect(await page.content()).not.toContain(secret);
});

// AC: SPEC-0009 AC-15
test("the recovery link reads its ticket from the fragment only", async ({ page }) => {
  await page.goto(`/recover?mock=fresh#token=${RECOVERY_TICKET}`);
  await expect.poll(() => page.url()).not.toContain(RECOVERY_TICKET);
  await page.getByLabel("New password", { exact: true }).fill(NEW_PASSWORD);
  await page.getByLabel("Repeat the new password").fill(NEW_PASSWORD);
  await page.getByRole("button", { name: "Save password and sign in" }).press("Enter");
  await expect(page.getByRole("heading", { level: 1, name: "Servers" })).toBeVisible();
  expect(await storedText(page)).not.toContain(RECOVERY_TICKET);
});

interface State {
  name: string;
  open: (page: Page) => Promise<void>;
}

const states: State[] = [
  {
    name: "/login with providers and passkey button",
    open: async (page) => {
      await page.goto("/login?mock=servers");
      await expect(page.getByRole("link", { name: "Sign in with Firmen-Login" })).toBeVisible();
    },
  },
  {
    name: "/login with the OAuth failure",
    open: async (page) => {
      await page.goto("/login?mock=fresh#error=oauth_failed");
      await expect(
        page.getByText("Signing in with the external account did not work"),
      ).toBeVisible();
    },
  },
  {
    name: "/login/mfa with every factor",
    open: async (page) => {
      await page.goto("/login?mock=mfa");
      await signInWithPassword(page);
      await expect(page.getByLabel("6-digit code")).toBeVisible();
    },
  },
  {
    name: "/login/mfa ended",
    open: async (page) => {
      await page.goto("/login/mfa?mock=fresh");
      await expect(
        page.getByRole("heading", { name: "This sign-in step has ended" }),
      ).toBeVisible();
    },
  },
  {
    name: "/login/setup with the QR code",
    open: async (page) => {
      await page.goto("/login?mock=mfa-setup");
      await signInWithPassword(page);
      await page.getByRole("button", { name: "Use an authenticator app" }).click();
      await expect(page.getByLabel("Code from the app")).toBeVisible();
    },
  },
  {
    name: "/recover invalid",
    open: async (page) => {
      await page.goto("/recover?mock=fresh");
      await expect(
        page.getByRole("heading", { name: "This recovery link does not work" }),
      ).toBeVisible();
    },
  },
  {
    name: "/account/security filled",
    open: async (page) => {
      await page.goto("/account/security?mock=servers");
      await expect(page.getByText("Blocked")).toBeVisible();
      await expect(page.getByText("This session")).toBeVisible();
    },
  },
  {
    name: "/account/security empty",
    open: async (page) => {
      await page.goto("/account/security?mock=empty");
      await expect(page.getByText("You have no passkeys yet.")).toBeVisible();
    },
  },
  {
    name: "/account/security loading",
    open: async (page) => {
      await page.goto("/account/security?mock=loading");
      await expect(page.getByText("Loading your passkeys…")).toBeAttached();
    },
  },
  {
    name: "/account/security error",
    open: async (page) => {
      await page.goto("/account/security?mock=error");
      await expect(page.getByText("Your passkeys could not be loaded")).toBeVisible({
        timeout: RETRIED_ERROR_TIMEOUT,
      });
    },
  },
  {
    name: "the sudo dialog",
    open: async (page) => {
      await page.goto("/account/security?mock=servers");
      await page.getByRole("button", { name: "Sign out all other sessions" }).click();
      await expect(page.getByRole("dialog", { name: "Confirm it is you" })).toBeVisible();
    },
  },
  {
    name: "/account/api-keys with the new key",
    open: async (page) => {
      await page.goto("/account/api-keys?mock=servers");
      await page.getByRole("button", { name: "New API key" }).click();
      await page.getByLabel("Description").fill("CI");
      await page.getByRole("button", { name: "Create key" }).click();
      await confirmSudoWithPassword(page);
      await expect(page.getByRole("heading", { name: "Your new API key" })).toBeVisible();
    },
  },
  {
    name: "the account TOTP enrollment dialog",
    open: async (page) => {
      await page.goto("/account/security?mock=empty");
      await page.getByRole("button", { name: "Set up authenticator app" }).click();
      await confirmSudoWithPassword(page);
      const dialog = page.getByRole("dialog", { name: "Set up an authenticator app" });
      await expect(dialog.getByLabel("Code from the app")).toBeVisible();
    },
  },
  {
    name: "the recovery codes after a regeneration",
    open: async (page) => {
      await page.goto("/account/security?mock=servers");
      await page.getByRole("button", { name: "Create new codes" }).click();
      await confirmSudoWithPassword(page);
      await page
        .getByRole("alertdialog", { name: "Create new recovery codes?" })
        .getByRole("button", { name: "Create new codes" })
        .click();
      await expect(page.getByText(/Your old recovery codes no longer work/)).toBeVisible();
      // The confirmation closes with a fade; axe measures only the settled page.
      await expect(
        page.getByRole("alertdialog", { name: "Create new recovery codes?" }),
      ).toBeHidden();
    },
  },
  {
    name: "the add passkey dialog",
    open: async (page) => {
      await page.goto("/account/security?mock=empty");
      await page.getByRole("button", { name: "Add passkey" }).click();
      await confirmSudoWithPassword(page);
      await expect(page.getByRole("dialog", { name: "Add a passkey" })).toBeVisible();
    },
  },
  {
    name: "/admin/api-keys",
    open: async (page) => {
      await page.goto("/admin/api-keys?mock=servers");
      await expect(page.getByText("Abrechnung")).toBeVisible();
    },
  },
  {
    name: "/admin/identity-providers",
    open: async (page) => {
      await page.goto("/admin/identity-providers?mock=servers");
      await expect(page.getByRole("link", { name: "Firmen-Login" })).toBeVisible();
    },
  },
  {
    name: "/admin/identity-providers/$idpId",
    open: async (page) => {
      await page.goto("/admin/identity-providers/idp_01jd0000000000000000000001?mock=servers");
      await expect(page.getByLabel("Issuer")).toBeDisabled();
    },
  },
  {
    name: "/admin/identity-providers/new with field errors",
    open: async (page) => {
      await page.goto("/admin/identity-providers/new?mock=servers");
      await page.getByRole("button", { name: "Create provider" }).click();
      await expect(page.getByLabel("Issuer")).toHaveAttribute("aria-invalid", "true");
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

// AC: SPEC-0009 AC-15
test("the sudo dialog keeps focus inside and returns it on Escape", async ({ page }) => {
  await page.goto("/account/security?mock=servers");
  const trigger = page.getByRole("button", { name: "Sign out all other sessions" });
  await trigger.focus();
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("dialog", { name: "Confirm it is you" });
  await expect(dialog).toBeVisible();
  const focusInside = () => dialog.evaluate((element) => element.contains(document.activeElement));
  // The dialog moves focus in once its methods have loaded.
  await expect.poll(focusInside).toBe(true);
  for (let step = 0; step < 8; step += 1) {
    await page.keyboard.press("Tab");
    // Base UI's focus guards hand the focus back into the dialog; it never stays outside.
    await expect.poll(focusInside).toBe(true);
  }
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();
  await expect(trigger).toBeFocused();
});

test.describe("reflow at 320 CSS px with long German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  const pages: [string, (page: Page) => Promise<void>][] = [
    [
      "/login?mock=servers",
      async (page) => {
        await expect(page.getByRole("link", { name: "Mit Firmen-Login anmelden" })).toBeVisible();
      },
    ],
    [
      "/login/mfa",
      async (page) => {
        await page.goto("/login?mock=mfa");
        await signInWithPasswordDe(page);
        await expect(page.getByLabel("6-stelliger Code")).toBeVisible();
      },
    ],
    [
      "/login/setup",
      async (page) => {
        await page.goto("/login?mock=mfa-setup");
        await signInWithPasswordDe(page);
        await page.getByRole("button", { name: "Eine Authenticator-App verwenden" }).click();
        await expect(page.getByLabel("Code aus der App")).toBeVisible();
      },
    ],
    [
      "/account/security?mock=servers",
      async (page) => {
        await expect(page.getByText(/Passwort-Manager-auf-dem-Arbeitsrechner/)).toBeVisible();
      },
    ],
    [
      "/account/api-keys?mock=servers",
      async (page) => {
        await expect(page.getByText(/Backup-Automatisierung/)).toBeVisible();
      },
    ],
    [
      "/admin/identity-providers/idp_01jd0000000000000000000001?mock=servers",
      async (page) => {
        await expect(page.getByLabel("Issuer")).toBeVisible();
      },
    ],
    [
      "the sudo dialog",
      async (page) => {
        await page.goto("/account/security?mock=servers");
        await page.getByRole("button", { name: "Alle anderen Sitzungen abmelden" }).click();
        await expect(
          page.getByRole("dialog", { name: "Bestätigen Sie, dass Sie es sind" }),
        ).toBeVisible();
      },
    ],
    [
      "the account TOTP enrollment dialog",
      async (page) => {
        await page.goto("/account/security?mock=empty");
        await page.getByRole("button", { name: "Authenticator-App einrichten" }).click();
        await confirmSudoWithPassword(page, {
          title: "Bestätigen Sie, dass Sie es sind",
          password: "Passwort",
        });
        await expect(
          page
            .getByRole("dialog", { name: "Authenticator-App einrichten" })
            .getByLabel("Code aus der App"),
        ).toBeVisible();
      },
    ],
    [
      "/recover?mock=fresh",
      async (page) => {
        await expect(
          page.getByRole("heading", { name: "Dieser Wiederherstellungslink funktioniert nicht" }),
        ).toBeVisible();
      },
    ],
  ];

  for (const [path, ready] of pages) {
    // AC: SPEC-0009 AC-15
    test(`${path} does not scroll horizontally`, async ({ page }) => {
      if (path.includes("?")) await page.goto(path);
      await ready(page);
      // A locator, not a role: an open modal hides the page's h1 from the accessibility tree.
      await expect(page.locator("main h1").first()).toBeVisible();
      await expectNoHorizontalScroll(page);
      // An open dialog is fixed-positioned; its own content must not overflow either.
      for (const dialog of await page.getByRole("dialog").all()) {
        expect(
          await dialog.evaluate((element) => element.scrollWidth - element.clientWidth),
        ).toBeLessThanOrEqual(0);
      }
    });
  }
});

async function signInWithPasswordDe(page: Page) {
  await page.getByLabel("Benutzername oder E-Mail-Adresse").fill("admin");
  await page.getByLabel("Passwort", { exact: true }).fill(MOCK_PASSWORD);
  await page.getByRole("button", { name: "Anmelden", exact: true }).click();
}
