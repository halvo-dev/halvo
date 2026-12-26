// WCAG 2.4.3: after a removal the focus stays on the page, at the next row,
// the previous one, the add button or the heading, never on the document. One
// case per list of the account and administration pages, by keyboard only.
import { expect, type Page, test } from "@playwright/test";
import { MOCK_PASSWORD } from "./helpers";

type Role = "button" | "heading" | "combobox" | "link";

interface Step {
  /** The control that starts the removal, and its menu item if it is a menu. */
  open: string;
  item?: string;
  /** The button that confirms; left out when the control acts at once. */
  confirm?: string;
  /** Where the focus has to be afterwards. */
  focus: [Role, string];
}

const CASES: { name: string; path: string; mock?: string; steps: Step[] }[] = [
  {
    name: "passkeys",
    path: "/account/security",
    steps: [
      {
        open: "Remove passkey Passwort-Manager",
        confirm: "Remove",
        focus: ["button", "Remove passkey Alter Sicherheitsschlüssel"],
      },
      {
        open: "Remove passkey Alter Sicherheitsschlüssel",
        confirm: "Remove",
        focus: ["button", "Add passkey"],
      },
    ],
  },
  {
    name: "sessions",
    path: "/account/security",
    steps: [
      {
        open: "Sign out session Firefox",
        confirm: "Sign out",
        focus: ["button", "Sign out session Safari on iPhone"],
      },
      {
        open: "Sign out session Safari on iPhone",
        confirm: "Sign out",
        focus: ["heading", "Sessions"],
      },
    ],
  },
  {
    name: "all other sessions",
    path: "/account/security",
    steps: [
      {
        open: "Sign out all other sessions",
        confirm: "Sign out",
        focus: ["heading", "Sessions"],
      },
    ],
  },
  {
    name: "linked accounts",
    path: "/account/security",
    steps: [
      {
        open: "Unlink Firmen-Login",
        confirm: "Unlink",
        focus: ["heading", "Linked accounts"],
      },
    ],
  },
  {
    name: "API keys",
    path: "/account/api-keys",
    steps: [
      {
        open: "Delete API key Monitoring",
        confirm: "Delete",
        focus: ["button", "Delete API key Backup-Automatisierung"],
      },
      {
        open: "Delete API key Deploy-Skript",
        confirm: "Delete",
        focus: ["button", "Delete API key Backup-Automatisierung"],
      },
    ],
  },
  {
    name: "SSH keys",
    path: "/account/ssh-keys",
    steps: [
      {
        open: "Remove SSH key Arbeitsrechner",
        confirm: "Remove",
        focus: ["button", "Remove SSH key CI"],
      },
      { open: "Remove SSH key CI", confirm: "Remove", focus: ["button", "Add SSH key"] },
    ],
  },
  {
    name: "sign-in providers",
    path: "/admin/identity-providers",
    steps: [
      {
        open: "Delete provider Firmen-Login",
        confirm: "Delete",
        focus: ["button", "Delete provider GitHub"],
      },
    ],
  },
  {
    name: "database hosts",
    path: "/admin/database-hosts",
    steps: [
      {
        open: "More actions for Externer MySQL-Cluster",
        item: "Delete",
        confirm: "Delete",
        focus: ["button", "More actions for MariaDB auf Knoten 1"],
      },
    ],
  },
  {
    name: "orphaned databases",
    path: "/admin/database-hosts/orphaned",
    steps: [
      { open: "Forget: s7x9w2k4p", confirm: "Forget", focus: ["heading", "Orphaned databases"] },
    ],
  },
  {
    name: "backup targets",
    path: "/admin/backups/targets",
    steps: [
      {
        open: "More actions for S3 Hetzner",
        item: "Delete",
        confirm: "Delete",
        focus: ["button", "More actions for Lokale Sicherungen"],
      },
    ],
  },
  {
    name: "suspicious backup data",
    path: "/admin/backups/suspicious",
    steps: [
      {
        open: "Delete Unknown snapshot",
        confirm: "Delete",
        focus: ["button", "Delete Unknown path"],
      },
    ],
  },
  {
    name: "backups",
    path: "/admin/backups",
    steps: [
      {
        open: "Actions for Nightly",
        item: "Delete",
        confirm: "Delete",
        focus: ["button", "Actions for With unreadable files"],
      },
    ],
  },
  {
    name: "egg index sources",
    path: "/admin/egg-index",
    steps: [
      {
        open: "Delete the source Community-Eggs",
        confirm: "Delete",
        focus: ["button", "Delete the source Halvo"],
      },
      { open: "Delete the source Halvo", confirm: "Delete", focus: ["heading", "Sources"] },
    ],
  },
  {
    name: "a log day",
    path: "/admin/logs",
    steps: [{ open: "Delete the day", confirm: "Delete the day", focus: ["combobox", "Day"] }],
  },
  {
    name: "banners on a page",
    path: "/account/preferences",
    mock: "notifications",
    steps: [
      { open: "Dismiss", focus: ["button", "Dismiss"] },
      { open: "Dismiss", focus: ["heading", "Preferences"] },
    ],
  },
];

/** A PNG of one pixel. */
const PIXEL =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==";

const sudoDialog = (page: Page) => page.getByRole("dialog", { name: "Confirm it is you" });

async function confirmSudo(page: Page) {
  await sudoDialog(page).locator("input[type=password]").focus();
  await page.keyboard.type(MOCK_PASSWORD);
  await page.keyboard.press("Enter");
  await expect(sudoDialog(page)).toBeHidden();
}

/** The confirmation the action asks for, after the sudo dialog if the panel wants it. */
async function confirm(page: Page, label: string) {
  await expect(page.getByRole("alertdialog").or(sudoDialog(page))).toBeVisible();
  if (await sudoDialog(page).isVisible()) await confirmSudo(page);
  const confirmation = page.getByRole("alertdialog");
  const button = confirmation.getByRole("button", { name: label }).last();
  await button.focus();
  await page.keyboard.press("Enter");
  await expect(confirmation).toBeHidden();
}

test.describe("the focus after a removal", () => {
  for (const { name, path, mock, steps } of CASES) {
    test(name, async ({ page }) => {
      await page.goto(`${path}?mock=${mock ?? "servers"}`);
      if (path === "/admin/logs") {
        // Today's file is still written to; the day before can be deleted.
        await page.getByRole("combobox", { name: "Day" }).selectOption({ index: 1 });
      }
      for (const { open, item, confirm: label, focus } of steps) {
        const openers = page.getByRole("main").getByRole("button", { name: open });
        const opener = openers.first();
        await opener.focus();
        const before = await openers.count();
        await page.keyboard.press("Enter");
        if (item !== undefined) {
          await page.getByRole("menuitem", { name: item }).focus();
          await page.keyboard.press("Enter");
        }
        if (label !== undefined) await confirm(page, label);
        await expect(openers).toHaveCount(before - 1);
        const [role, target] = focus;
        await expect(page.getByRole(role, { name: target }).first()).toBeFocused();
      }
    });
  }
});

test.describe("the focus after an action that keeps the page", () => {
  test("cancelling the form of a new API key returns to its button", async ({ page }) => {
    await page.goto("/account/api-keys?mock=servers");
    const add = page.getByRole("button", { name: "New API key" });
    await add.focus();
    await page.keyboard.press("Enter");
    const cancel = page.getByRole("main").getByRole("button", { name: "Cancel" });
    await cancel.focus();
    await page.keyboard.press("Enter");
    await expect(add).toBeFocused();
  });

  test("removing the logo goes to its upload button", async ({ page }) => {
    await page.goto("/admin/settings?section=appearance&mock=servers");
    const upload = page.getByRole("button", { name: "Upload a logo" });
    await expect(upload).toBeVisible();
    await page
      .locator("input[type=file]")
      .first()
      .setInputFiles({
        name: "logo.png",
        mimeType: "image/png",
        buffer: Buffer.from(PIXEL, "base64"),
      });
    const remove = page.getByRole("button", { name: "Remove the logo" });
    await remove.focus();
    await page.keyboard.press("Enter");
    await confirm(page, "Remove");
    await expect(remove).toBeHidden();
    await expect(upload).toBeFocused();
  });

  test("marking an entry as reviewed goes to its heading", async ({ page }) => {
    await page.goto("/admin/backups/suspicious?mock=servers");
    const reviewed = page.getByRole("button", { name: "Mark as reviewed" });
    await reviewed.first().focus();
    const before = await reviewed.count();
    await page.keyboard.press("Enter");
    await expect(reviewed).toHaveCount(before - 1);
    await expect(page.getByRole("heading", { name: /^Unknown snapshot/ })).toBeFocused();
  });
});
