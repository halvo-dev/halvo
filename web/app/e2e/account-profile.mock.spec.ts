// TASK-0176 (SPEC-0009 D25, D26, D33, D46, D80, D88; P-AUTH-09): the profile
// on /account, the email change through its fragment link, and the account
// deletion in the mock build — keyboard only where it matters, axe in light
// and dark, reflow at 320 CSS px with German text in the formal "Sie".
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { MOCK_PASSWORD } from "./helpers";

/** Fixtures of src/mocks/auth-account.ts (not credentials). */
const EMAIL_TOKEN = "mock-email-change-token-0123456789abcdefghijklmn";
const LIMITED_TOKEN = "mock-email-limited-token-0123456789abcdefghijklm";

async function storedText(page: Page): Promise<string> {
  return page.evaluate(() => JSON.stringify({ ...window.sessionStorage, ...window.localStorage }));
}

async function confirmSudo(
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

test("changes the username and the email address through the fragment link, keyboard only", async ({
  page,
}) => {
  await page.goto("/account?mock=empty");
  const profile = page.getByRole("region", { name: "Profile" });
  const username = profile.getByLabel("Username");
  await expect(username).toHaveValue("admin");
  await username.focus();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.type("panel-admin");
  await page.keyboard.press("Enter");
  await confirmSudo(page);
  // Every form has its own live region, and the section one before them.
  await expect(profile.getByRole("status").filter({ hasText: "Your username" })).toHaveText(
    "Your username is now panel-admin. Use it for the next sign-in and for SFTP.",
  );
  // The page header shows the session's username.
  const identity = page.getByRole("region", { name: "Your account" });
  await expect(identity.getByText("panel-admin", { exact: true })).toBeVisible();

  // The sudo window is open now: the email request needs no second confirmation.
  const email = profile.getByLabel("New email address");
  await email.focus();
  await page.keyboard.type("new-address@example.org");
  await page.keyboard.press("Enter");
  await expect(
    profile.getByText(/We sent a confirmation link to new-address@example.org/),
  ).toBeVisible();
  await expect(profile.getByText("admin@example.com")).toBeVisible();

  // The mail link: the token is only in the fragment and leaves the address bar at once.
  await page.goto(`/account/email/confirm#token=${EMAIL_TOKEN}`);
  await expect(
    page.getByRole("heading", { level: 1, name: "Confirm your new email address" }),
  ).toBeVisible();
  await expect.poll(() => page.url()).not.toContain(EMAIL_TOKEN);
  const confirm = page.getByRole("button", { name: "Confirm email address" });
  await confirm.focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: "Your email address was changed" })).toBeFocused();
  expect(page.url()).not.toContain(EMAIL_TOKEN);
  expect(await storedText(page)).not.toContain(EMAIL_TOKEN);

  // Every session was signed out; the new address signs in.
  await page.getByRole("link", { name: "Sign in" }).click();
  await page.getByLabel("Username or email address").fill("new-address@example.org");
  await page.getByLabel("Password").fill(MOCK_PASSWORD);
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Servers" })).toBeVisible();
  await page.goto("/account");
  await expect(
    page.getByRole("region", { name: "Profile" }).getByText("new-address@example.org"),
  ).toBeVisible();
});

test("the confirm page: one text for every refused link, the IP limit with its wait", async ({
  page,
}) => {
  await page.goto("/account?mock=fresh");
  await page.goto(`/account/email/confirm#token=${LIMITED_TOKEN}`);
  await page.getByRole("button", { name: "Confirm email address" }).click();
  await expect(page.getByRole("alert")).toHaveText(
    "Too many attempts from your network. Try again in 30 minutes.",
  );
  await expect(page.getByRole("button", { name: "Confirm email address" })).toBeVisible();

  // No open change in this state: the panel answers token_invalid. (Leave the
  // page first: a link that differs only in its fragment is no new page load.)
  await page.goto("/login");
  await page.goto(`/account/email/confirm#token=${EMAIL_TOKEN}`);
  await page.getByRole("button", { name: "Confirm email address" }).click();
  await expect(
    page.getByRole("heading", { name: "This confirmation link does not work" }),
  ).toBeFocused();

  // A token in the query is refused without a request (D80).
  const requests: string[] = [];
  page.on("request", (request) => {
    if (request.url().includes("/email/confirm")) requests.push(request.url());
  });
  await page.goto(`/account/email/confirm?token=${EMAIL_TOKEN}`);
  await expect(
    page.getByRole("heading", { name: "This confirmation link does not work" }),
  ).toBeVisible();
  await expect.poll(() => page.url()).not.toContain("token");
  expect(requests.filter((url) => url.includes("/api/"))).toEqual([]);
});

test("deletes an account after sudo, the password and the username, and signs out", async ({
  page,
}) => {
  // "player" shares Lobby with the admin and owns no server. Reach /account
  // inside the SPA, so the back button below has a signed-in page to return to.
  await page.goto("/servers?mock=subuser");
  await page.getByRole("button", { name: "User menu" }).click();
  await page.getByRole("menuitem", { name: "Account and password" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Account" })).toBeVisible();
  const trigger = page.getByRole("button", { name: "Delete account…" });
  await trigger.focus();
  await page.keyboard.press("Enter");
  await confirmSudo(page);
  const dialog = page.getByRole("alertdialog", { name: "Delete your account permanently?" });
  await expect(dialog).toBeVisible();
  const password = dialog.getByLabel("Password");
  await expect(password).toBeFocused();
  await page.keyboard.type("wrong password");
  await page.keyboard.press("Tab");
  await page.keyboard.type("player");
  await page.keyboard.press("Enter");
  await expect(dialog.getByText("The password is not correct.")).toBeVisible();
  await expect(password).toBeFocused();
  await page.keyboard.type(MOCK_PASSWORD);
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(/\/account\/deleted$/);
  await expect(page.getByRole("heading", { level: 1, name: "Account deleted" })).toBeVisible();
  expect(await storedText(page)).not.toContain(MOCK_PASSWORD);
  // Back to the signed-in pages: nothing cached is shown, the sign-in is asked for.
  await page.goBack();
  await expect(page).toHaveURL(/\/login/);
  await expect(page.getByRole("region", { name: "Profile" })).toHaveCount(0);
  await expect(page.getByText("player@example.com")).toHaveCount(0);
  // The session is gone: the account pages ask for a sign-in.
  await page.goto("/account");
  await expect(page).toHaveURL(/\/login/);
});

test("refuses the deletion of the only root admin and of an owner of servers", async ({ page }) => {
  await page.goto("/account?mock=empty");
  await page.getByRole("button", { name: "Delete account…" }).click();
  await confirmSudo(page);
  const dialog = page.getByRole("alertdialog", { name: "Delete your account permanently?" });
  await dialog.getByLabel("Password").fill(MOCK_PASSWORD);
  await dialog.getByLabel(/Type your username/).fill("admin");
  await dialog.getByRole("button", { name: "Delete account permanently" }).click();
  await expect(dialog.getByRole("alert")).toHaveText(/You are the only root administrator/);
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();
  await expect(page.getByRole("button", { name: "Delete account…" })).toBeFocused();

  await page.goto("/account?mock=suspended");
  await page.getByRole("button", { name: "Delete account…" }).click();
  await confirmSudo(page);
  await dialog.getByLabel("Password").fill(MOCK_PASSWORD);
  await dialog.getByLabel(/Type your username/).fill("player");
  await dialog.getByRole("button", { name: "Delete account permanently" }).click();
  await expect(dialog.getByRole("alert")).toHaveText(/You still own servers/);
});

const states: { name: string; open: (page: Page) => Promise<void> }[] = [
  {
    name: "/account",
    open: async (page) => {
      await page.goto("/account?mock=servers");
      await expect(
        page.getByRole("region", { name: "Profile" }).getByLabel("Username"),
      ).toBeVisible();
    },
  },
  {
    name: "/account with field errors",
    open: async (page) => {
      await page.goto("/account?mock=empty");
      const profile = page.getByRole("region", { name: "Profile" });
      await profile.getByRole("button", { name: "Change username" }).click();
      await profile.getByRole("button", { name: "Send confirmation link" }).click();
      await expect(profile.getByLabel("New email address")).toHaveAttribute("aria-invalid", "true");
    },
  },
  {
    name: "the deletion dialog",
    open: async (page) => {
      await page.goto("/account?mock=empty");
      await page.getByRole("button", { name: "Delete account…" }).click();
      await confirmSudo(page);
      const dialog = page.getByRole("alertdialog", { name: "Delete your account permanently?" });
      await dialog.getByRole("button", { name: "Delete account permanently" }).click();
      await expect(dialog.getByLabel("Password")).toHaveAttribute("aria-invalid", "true");
    },
  },
  {
    name: "/account/email/confirm",
    open: async (page) => {
      await page.goto("/account?mock=fresh");
      await page.goto(`/account/email/confirm#token=${EMAIL_TOKEN}`);
      await expect(page.getByRole("button", { name: "Confirm email address" })).toBeVisible();
    },
  },
  {
    name: "/account/email/confirm refused",
    open: async (page) => {
      await page.goto("/account/email/confirm?mock=fresh");
      await expect(
        page.getByRole("heading", { name: "This confirmation link does not work" }),
      ).toBeVisible();
    },
  },
  {
    name: "/account/deleted",
    open: async (page) => {
      await page.goto("/account/deleted?mock=fresh");
      await expect(page.getByRole("heading", { name: "Account deleted" })).toBeVisible();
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

test.describe("reflow at 320 CSS px with German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  const pages: [string, (page: Page) => Promise<void>][] = [
    [
      "/account with a sent link and an error",
      async (page) => {
        await page.goto("/account?mock=empty");
        const profile = page.getByRole("region", { name: "Profil" });
        await profile.getByRole("button", { name: "Benutzernamen ändern" }).click();
        await expect(profile.getByText("Das ist bereits Ihr Benutzername.")).toBeVisible();
        await profile
          .getByLabel("Neue E-Mail-Adresse")
          .fill(
            "eine-sehr-lange-adresse-fuer-den-umbruchtest@firma-mit-sehr-langem-domainnamen.example.com",
          );
        await profile.getByRole("button", { name: "Bestätigungslink senden" }).click();
        await confirmSudo(page, {
          title: "Bestätigen Sie, dass Sie es sind",
          password: "Passwort",
        });
        await expect(profile.getByText(/Wir haben einen Bestätigungslink an/)).toBeVisible();
      },
    ],
    [
      "the deletion dialog",
      async (page) => {
        await page.goto("/account?mock=empty");
        await page.getByRole("button", { name: "Konto löschen …" }).click();
        await confirmSudo(page, {
          title: "Bestätigen Sie, dass Sie es sind",
          password: "Passwort",
        });
        const dialog = page.getByRole("alertdialog", { name: "Ihr Konto endgültig löschen?" });
        await dialog.getByRole("button", { name: "Konto endgültig löschen" }).click();
        await expect(
          dialog.getByText(
            "Geben Sie zur Bestätigung Ihren Benutzernamen genau wie angezeigt ein.",
          ),
        ).toBeVisible();
      },
    ],
    [
      "/account/email/confirm",
      async (page) => {
        await page.goto("/account?mock=fresh");
        await page.goto(`/account/email/confirm#token=${LIMITED_TOKEN}`);
        await page.getByRole("button", { name: "E-Mail-Adresse bestätigen" }).click();
        await expect(page.getByRole("alert")).toHaveText(/Zu viele Versuche aus Ihrem Netzwerk/);
      },
    ],
    [
      "/account/email/confirm refused",
      async (page) => {
        await page.goto("/account/email/confirm?mock=fresh");
        await expect(
          page.getByRole("heading", { name: "Dieser Bestätigungslink funktioniert nicht" }),
        ).toBeVisible();
      },
    ],
  ];

  for (const [name, ready] of pages) {
    test(`${name} does not scroll horizontally`, async ({ page }) => {
      await ready(page);
      await expect(page.locator("main h1").first()).toBeVisible();
      await expectNoHorizontalScroll(page);
      for (const dialog of await page.getByRole("alertdialog").all()) {
        expect(
          await dialog.evaluate((element) => element.scrollWidth - element.clientWidth),
        ).toBeLessThanOrEqual(0);
      }
    });
  }
});
