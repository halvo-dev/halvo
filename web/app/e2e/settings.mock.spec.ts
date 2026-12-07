// SPEC-0008 AC-14 (settings part), TASK-0101 AC-1: axe on the settings and
// mail settings pages in both color schemes (locked fields, not configured,
// a failed test mail with the server's answer, a pending reset), reflow at
// 320 CSS px with long German text, and saving, the field error focus, the
// password removal and the test mail with the keyboard only.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { MOCK_PASSWORD, pressButton } from "./helpers";

// TASK-0305: the activity and webhook keys live in the "Backups and logs" area.
const GENERAL = "/admin/settings";
const MAIL = "/admin/settings/mail";

/**
 * The mail keys are root-only (contracts/settings.yaml, SPEC-0009 D49, D84): the
 * mock panel answers sudo_required outside sudo mode, so the first save asks.
 */
async function confirmSudo(page: Page) {
  const dialog = page.getByRole("dialog", { name: "Confirm it is you" });
  await expect(dialog).toBeVisible();
  await dialog
    .getByLabel("Password", { exact: true })
    .and(page.locator("input[type=password]"))
    .focus();
  await page.keyboard.type(MOCK_PASSWORD);
  await page.keyboard.press("Enter");
  await expect(dialog).toBeHidden();
}

/** The page's one save bar (TASK-0288), shown while there are unsaved changes. */
function saveBar(page: Page) {
  return page.getByRole("region", { name: "Unsaved changes" });
}

interface PageState {
  name: string;
  open: (page: Page) => Promise<void>;
}

async function sendTestMail(page: Page, to: string) {
  const test = page.getByRole("region", { name: /Test mail|Testmail/ });
  await test.getByLabel(/Recipient|Empfänger/).fill(to);
  await test.getByRole("button", { name: /Send test mail|Testmail senden/ }).click();
  await expect(test.locator("[data-test-result]")).toBeVisible();
}

const states: PageState[] = [
  {
    name: "general settings with a locked key",
    open: async (page) => {
      await page.goto(`${GENERAL}?mock=servers#data`);
      await expect(
        page.locator('[data-setting="activity.retention_days"] [data-badge=locked]'),
      ).toBeVisible();
    },
  },
  {
    name: "general settings with a pending reset",
    open: async (page) => {
      await page.goto(`${GENERAL}?mock=servers#data`);
      await page
        .getByRole("button", { name: "Reset to default: Keep webhook deliveries for (days)" })
        .click();
      await expect(page.getByText("Goes back to the default (30) when you save.")).toBeVisible();
    },
  },
  {
    name: "mail settings configured",
    open: async (page) => {
      await page.goto(`${MAIL}?mock=servers`);
      await expect(page.getByText(/A password is stored/)).toBeVisible();
    },
  },
  {
    name: "mail settings not configured",
    open: async (page) => {
      await page.goto(`${MAIL}?mock=empty`);
      await expect(page.getByText("Mail is not set up", { exact: true })).toBeVisible();
    },
  },
  {
    name: "mail settings with a failed test mail and the unencrypted warning",
    open: async (page) => {
      await page.goto(`${MAIL}?mock=servers`);
      await page.getByLabel("Encryption").selectOption("none");
      await expect(page.locator("[data-warning=mail-unencrypted]")).toBeVisible();
      await sendTestMail(page, "fail@example.com");
      await expect(page.locator("[data-test-detail]")).toContainText("550 5.1.1");
    },
  },
  {
    name: "server backups with the backup mails",
    open: async (page) => {
      await page.goto("/servers/srv_01jd0000000000000000000001/backups?mock=servers");
      // TASK-0306: the backup mails open in a side sheet.
      await page.getByRole("button", { name: "Backup notifications" }).click();
      await expect(page.getByRole("checkbox", { name: "Manual backups" })).toBeVisible();
    },
  },
];

for (const colorScheme of ["light", "dark"] as const) {
  for (const state of states) {
    // AC: SPEC-0008 AC-14
    test(`axe: ${state.name} (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await state.open(page);
      await expectNoAxeViolations(page);
    });
  }
}

test.describe("reflow at 320 CSS px with long German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  // AC: SPEC-0008 AC-14
  test("no horizontal scroll on the general settings", async ({ page }) => {
    await page.goto(`${GENERAL}?mock=servers#data`);
    await expect(page.getByText("HALVO_ACTIVITY_RETENTION_DAYS")).toBeVisible();
    await expectNoHorizontalScroll(page);
  });

  // AC: SPEC-0008 AC-14
  test("no horizontal scroll on the mail settings with a failed test mail", async ({ page }) => {
    await page.goto(`${MAIL}?mock=servers`);
    await expect(page.getByRole("textbox", { name: "Absendername" })).toHaveValue(
      "Benachrichtigungsdienst-des-Weltenbummler-Minecraft-Netzwerks",
    );
    await sendTestMail(page, "fail-mit-einer-sehr-langen-adresse-ohne-umbruch@example.com");
    await expectNoHorizontalScroll(page);
  });

  // AC: SPEC-0008 AC-14
  test("no horizontal scroll on unconfigured mail", async ({ page }) => {
    await page.goto(`${MAIL}?mock=empty`);
    await expect(page.getByText("Mail ist nicht eingerichtet", { exact: true })).toBeVisible();
    await expectNoHorizontalScroll(page);
  });
});

test.describe("keyboard only", () => {
  // AC: SPEC-0008 AC-14
  test("an invalid port gets the focus; a valid one is saved and announced", async ({ page }) => {
    await page.goto(`${MAIL}?mock=servers`);
    const server = page.getByRole("region", { name: "Mail server" });
    const port = server.getByRole("textbox", { name: "Port", exact: true });
    await port.focus();
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.type("70000");
    await saveBar(page).getByRole("button", { name: "Save" }).focus();
    await page.keyboard.press("Enter");
    await expect(server.getByText("Enter a whole number from 1 to 65,535.")).toBeVisible();
    await expect(port).toBeFocused();
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.type("465");
    await server.getByLabel("Encryption").focus();
    await page.keyboard.press("Tab");
    await saveBar(page).getByRole("button", { name: "Save" }).focus();
    await page.keyboard.press("Enter");
    await confirmSudo(page);
    await expect(page.getByRole("status").filter({ hasText: "Settings saved." })).toBeVisible();
    // `?mock=servers` resets the mock state on every load, so the saved value
    // is checked through the PATCH answer: the port is now a database override.
    await expect(port).toHaveValue("465");
    await expect(server.locator('[data-setting="mail.port"] [data-badge=custom]')).toBeVisible();
  });

  // AC: SPEC-0008 AC-14
  test("Reset and Undo keep the focus on the swapped button", async ({ page }) => {
    await page.goto(`${GENERAL}?mock=servers#data`);
    const webhooks = page.getByRole("region", { name: "Webhooks" });
    await pressButton(page, "Reset to default: Keep webhook deliveries for (days)");
    const undo = webhooks.getByRole("button", { name: "Undo: Keep webhook deliveries for (days)" });
    await expect(undo).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(
      webhooks.getByRole("button", {
        name: "Reset to default: Keep webhook deliveries for (days)",
      }),
    ).toBeFocused();
  });

  // AC: SPEC-0008 AC-14
  test("remove the stored password and send a test mail", async ({ page }) => {
    await page.goto(`${MAIL}?mock=servers`);
    const server = page.getByRole("region", { name: "Mail server" });
    await pressButton(page, "Remove the stored password");
    await expect(server.getByText("The stored password is removed when you save.")).toBeVisible();
    // WCAG 2.4.3: the focus moves to the Undo that replaced the pressed button.
    await expect(server.getByRole("button", { name: "Undo: SMTP password" })).toBeFocused();
    await saveBar(page).getByRole("button", { name: "Save" }).focus();
    await page.keyboard.press("Enter");
    await confirmSudo(page);
    await expect(server.getByText("No password is stored.")).toBeVisible();

    const test = page.getByRole("region", { name: "Test mail" });
    await test.getByLabel("Recipient").focus();
    await page.keyboard.press("Tab");
    await expect(test.getByRole("button", { name: "Send test mail" })).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(test.locator("[data-test-result=ok]")).toContainText("admin@example.com");
  });
});
