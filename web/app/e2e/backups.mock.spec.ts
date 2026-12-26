// SPEC-0006 AC-30 (W part, TASK-0058): axe on every new backup page and dialog
// in both color schemes, reflow at 320 CSS px with long German text, and the
// create, restore and delete flows with the keyboard only.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { pressButton } from "./helpers";

const SERVER = "/servers/srv_01jd0000000000000000000001";
const BACKUPS = `${SERVER}/backups`;
const NODE = "/admin/nodes/node_01jd0000000000000000000001";

interface PageState {
  name: string;
  open: (page: Page) => Promise<void>;
}

const states: PageState[] = [
  {
    name: "server backups page with every state",
    open: async (page) => {
      await page.goto(`${BACKUPS}?mock=servers`);
      await expect(page.getByRole("table", { name: "Backups of Lobby" })).toBeVisible();
    },
  },
  {
    name: "server backups page with an expanded row",
    open: async (page) => {
      await page.goto(`${BACKUPS}?mock=servers`);
      await page
        .getByRole("button", { name: /^Details of / })
        .first()
        .click();
      await expect(page.locator("[data-slot=backup-details]").first()).toBeVisible();
    },
  },
  {
    name: "server backups page with the notifications sheet",
    open: async (page) => {
      await page.goto(`${BACKUPS}?mock=servers`);
      await page.getByRole("button", { name: "Backup notifications" }).click();
      await expect(page.getByRole("dialog", { name: "Backup mails" })).toBeVisible();
    },
  },
  {
    name: "server backups page with the create dialog",
    open: async (page) => {
      await page.goto(`${BACKUPS}?mock=servers`);
      await page.getByRole("button", { name: "Create backup" }).click();
      await expect(page.getByRole("dialog")).toBeVisible();
    },
  },
  {
    name: "server backups page with the restore dialog (replace)",
    open: async (page) => {
      await page.goto(`${BACKUPS}?mock=servers`);
      await page.getByRole("button", { name: "Restore Before the 1.21 update" }).click();
      await page.getByLabel("Replace", { exact: true }).check();
      await expect(page.getByRole("dialog")).toBeVisible();
    },
  },
  {
    name: "server backups page without targets or recovery words",
    open: async (page) => {
      await page.goto(`${BACKUPS}?mock=backups-unset`);
      await expect(page.getByText(/No backup target is set up/)).toBeVisible();
    },
  },
  {
    name: "server backups page turned off and empty",
    open: async (page) => {
      await page.goto("/servers/srv_01jd0000000000000000000002/backups?mock=servers");
      // TASK-0298 (§3.10): one empty state says backups are off.
      await expect(page.getByRole("heading", { name: "Backups are turned off" })).toBeVisible();
    },
  },
  {
    name: "server backups page after a restore that skipped absolute symlinks",
    open: async (page) => {
      await page.goto(`${BACKUPS}?mock=servers`);
      await page.getByRole("button", { name: "Restore Before the 1.21 update" }).click();
      await page.getByRole("dialog").getByRole("button", { name: "Merge files" }).click();
      await expect(
        page.getByRole("status", { name: "Absolute symbolic links were not restored" }),
      ).toBeVisible({ timeout: 20_000 });
    },
  },
  {
    name: "admin backup list",
    open: async (page) => {
      await page.goto("/admin/backups?mock=servers");
      await expect(page.locator("[data-badge=orphaned]").first()).toBeVisible();
    },
  },
  {
    // TASK-0290: the table with an expanded row and its open disclosure.
    name: "admin backup list with an expanded row",
    open: async (page) => {
      await page.goto("/admin/backups?mock=servers");
      await page.getByRole("button", { name: "Details of With unreadable files" }).click();
      await page.getByText("Technical details").click();
      await expect(page.getByText("Backup ID")).toBeVisible();
    },
  },
  {
    name: "admin backup list with no match",
    open: async (page) => {
      await page.goto("/admin/backups?mock=servers&state=failed&orphaned=true");
      await expect(page.getByText("No backup matches the filters")).toBeVisible();
    },
  },
  {
    name: "admin restore dialog",
    open: async (page) => {
      await page.goto("/admin/backups?mock=servers");
      await page.getByRole("button", { name: "Actions for Before the 1.21 update" }).click();
      await page.getByRole("menuitem", { name: "Restore into a server" }).click({ scroll: "none" });
      await expect(page.getByRole("dialog").getByLabel("Server")).toBeVisible();
    },
  },
  {
    name: "backup targets",
    open: async (page) => {
      await page.goto("/admin/backups/targets?mock=servers");
      await expect(page.getByRole("rowheader", { name: /^S3 Hetzner/ })).toBeVisible();
    },
  },
  {
    name: "backup targets with expanded details",
    open: async (page) => {
      await page.goto("/admin/backups/targets?mock=servers");
      await page
        .getByRole("button", { name: /^Details of / })
        .first()
        .click();
      await expect(page.locator("[data-slot=target-details]").first()).toBeVisible();
    },
  },
  {
    name: "backup target dialog (S3)",
    open: async (page) => {
      await page.goto("/admin/backups/targets?mock=servers");
      await page.getByRole("button", { name: "Edit S3 Hetzner" }).click();
      await expect(page.getByRole("dialog").getByLabel("Secret access key")).toBeVisible();
    },
  },
  {
    name: "suspicious data",
    open: async (page) => {
      await page.goto("/admin/backups/suspicious?mock=servers");
      await expect(page.getByRole("article", { name: "Unknown path" })).toBeVisible();
    },
  },
  {
    name: "recovery status with a rotation",
    open: async (page) => {
      await page.goto("/admin/backups/recovery?mock=servers");
      await expect(
        page.getByRole("region", { name: "Rotation of the recovery words" }),
      ).toBeVisible();
    },
  },
  {
    name: "recovery status not set up",
    open: async (page) => {
      await page.goto("/admin/backups/recovery?mock=backups-unset");
      await expect(page.getByText("No recovery words are set up")).toBeVisible();
    },
  },
  {
    name: "node page backups section",
    open: async (page) => {
      await page.goto(`${NODE}?tab=settings&mock=servers`);
      await expect(page.getByLabel("Backup target of this node")).toBeVisible();
    },
  },
  {
    name: "create a server from a backup",
    open: async (page) => {
      await page.goto("/admin/servers/new?mock=servers&from_backup=bkp_01jd0000000000000000000001");
      await expect(page.getByText("Addresses of the backed-up server")).toBeVisible();
    },
  },
];

for (const colorScheme of ["light", "dark"] as const) {
  for (const state of states) {
    // AC: SPEC-0006 AC-30
    test(`axe: ${state.name} (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await state.open(page);
      await expectNoAxeViolations(page);
    });
  }
}

test.describe("reflow at 320 CSS px with long German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });
  const pages: [string, string | RegExp][] = [
    [`${BACKUPS}?mock=servers`, /Sicherung der Hauptwelt/],
    [`${BACKUPS}?mock=backups-unset`, "Kein Backup-Ziel eingerichtet"],
    ["/admin/backups?mock=servers", /Altes-Hub-Netzwerk/],
    ["/admin/backups/targets?mock=servers", "Lokale Sicherungen auf dem Knoten"],
    ["/admin/backups/suspicious?mock=servers", "Unbekannter Pfad"],
    ["/admin/backups/recovery?mock=servers", "Erneuerung der Wiederherstellungswörter"],
    [`${NODE}?tab=settings&mock=servers`, "Backup-Ziel dieses Knotens"],
  ];
  for (const [path, text] of pages) {
    // AC: SPEC-0006 AC-30
    test(`no horizontal scroll: ${path}`, async ({ page }) => {
      await page.goto(path);
      await expect(page.getByText(text).first()).toBeVisible();
      await expectNoHorizontalScroll(page);
    });
  }

  // AC: SPEC-0006 AC-30
  test("no horizontal scroll in the restore and target dialogs", async ({ page }) => {
    await page.goto(`${BACKUPS}?mock=servers`);
    await page.getByRole("button", { name: "Before the 1.21 update wiederherstellen" }).click();
    await expect(page.getByRole("dialog")).toBeVisible();
    await expectNoHorizontalScroll(page);
    await page.goto("/admin/backups/targets?mock=servers");
    await page.getByRole("button", { name: "Ziel hinzufügen" }).click();
    await expect(page.getByRole("dialog")).toBeVisible();
    await expectNoHorizontalScroll(page);
  });

  // AC: SPEC-0006 AC-30
  test("no horizontal scroll: restore skip warning with 16 long paths (D112)", async ({ page }) => {
    await page.goto(`${BACKUPS}?mock=servers`);
    await page.getByRole("button", { name: "Before the 1.21 update wiederherstellen" }).click();
    await page.getByRole("dialog").getByRole("button", { name: "Dateien zusammenführen" }).click();
    const warning = page.getByRole("status", {
      name: "Absolute symbolische Links wurden nicht wiederhergestellt",
    });
    await expect(warning).toBeVisible({ timeout: 20_000 });
    await expect(warning.getByRole("listitem")).toHaveCount(16);
    await expect(warning.getByText("5 weitere übersprungene Links")).toBeVisible();
    await expectNoHorizontalScroll(page);
  });
});

test.describe("keyboard only", () => {
  // Task: TASK-0290 AC-03
  test("admin backups: sort, expand a row and rename from the row menu", async ({ page }) => {
    await page.goto("/admin/backups?mock=servers");
    const table = page.getByRole("table", { name: "Backups" });
    await expect(table).toBeVisible();
    const size = table.getByRole("button", { name: "Size" });
    await size.focus();
    await page.keyboard.press("Enter");
    await expect(table.getByRole("columnheader", { name: "Size" })).toHaveAttribute(
      "aria-sort",
      "ascending",
    );
    await expect(size).toBeFocused();
    const details = table.getByRole("button", { name: "Details of Nightly" });
    await details.focus();
    await page.keyboard.press("Enter");
    await expect(details).toHaveAttribute("aria-expanded", "true");
    const trigger = page.getByRole("button", { name: "Actions for Nightly" });
    await trigger.focus();
    await page.keyboard.press("ArrowDown");
    await expect(page.getByRole("menuitem").first()).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(trigger).toBeFocused();
    await page.keyboard.press("Enter");
    const rename = page.getByRole("menuitem", { name: "Rename or lock" });
    await rename.focus();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog", { name: "Edit Nightly" });
    await expect(dialog.getByLabel("Name")).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(trigger).toBeFocused();
  });

  // AC: SPEC-0006 AC-30
  test("create a backup, follow its progress, focus returns to the trigger", async ({ page }) => {
    await page.goto(`${BACKUPS}?mock=servers`);
    await expect(page.getByRole("table", { name: "Backups of Lobby" })).toBeVisible();
    await pressButton(page, "Create backup");
    const dialog = page.getByRole("dialog", { name: "Create a backup of Lobby" });
    await expect(dialog.getByLabel("Name (optional)")).toBeFocused();
    await page.keyboard.type("Tastatur-Backup");
    await page.keyboard.press("Tab");
    await expect(dialog.getByLabel("Files to leave out (optional)")).toBeFocused();
    await page.keyboard.type("logs/");
    await dialog.getByRole("button", { name: "Start backup" }).focus();
    await page.keyboard.press("Enter");
    await expect(dialog).toBeHidden();
    await expect(page.getByRole("button", { name: "Create backup" })).toBeFocused();
    const row = page.locator("tr[data-backup]").filter({ hasText: "Tastatur-Backup" });
    await expect(row.locator("[data-backup-state=succeeded]")).toBeVisible({ timeout: 15_000 });
  });

  // Task: TASK-0306 AC-03
  test("server backups: expand a row and open the notifications sheet", async ({ page }) => {
    await page.goto(`${BACKUPS}?mock=servers`);
    const table = page.getByRole("table", { name: "Backups of Lobby" });
    const details = table.getByRole("button", { name: "Details of Before the 1.21 update" });
    await details.focus();
    await page.keyboard.press("Enter");
    await expect(details).toHaveAttribute("aria-expanded", "true");
    const region = page.locator(`[id="${await details.getAttribute("aria-controls")}"]`);
    await expect(region.getByText("Technical details")).toBeVisible();
    await page.keyboard.press("Space");
    await expect(details).toHaveAttribute("aria-expanded", "false");
    await expect(region).toBeHidden();
    await pressButton(page, "Backup notifications");
    const sheet = page.getByRole("dialog", { name: "Backup mails" });
    await expect(sheet.getByLabel("Manual backups")).toBeVisible();
    // The save action stays in the sheet's footer, in view.
    await expect(sheet.getByRole("button", { name: "Save" })).toBeInViewport();
    await page.keyboard.press("Escape");
    await expect(sheet).toBeHidden();
    await expect(page.getByRole("button", { name: "Backup notifications" })).toBeFocused();
  });

  // AC: SPEC-0006 AC-30
  test("restore with replace, then the banner blocks the page", async ({ page }) => {
    await page.goto(`${BACKUPS}?mock=servers`);
    await pressButton(page, "Restore Before the 1.21 update");
    const dialog = page.getByRole("dialog");
    await expect(dialog.getByLabel("Merge", { exact: true })).toBeFocused();
    await page.keyboard.press("ArrowDown");
    await expect(dialog.getByLabel("Replace", { exact: true })).toBeChecked();
    await page.keyboard.press("Tab");
    await expect(
      dialog.getByLabel("I understand that all current files are replaced."),
    ).toBeFocused();
    await page.keyboard.press("Space");
    await dialog.getByRole("button", { name: "Replace all files" }).focus();
    await page.keyboard.press("Enter");
    // The server header explains the paused power actions in words of its own.
    await expect(
      page
        .locator("[data-banner=restoring]")
        .getByText(/A restore is about to start|A backup is being restored/),
    ).toBeVisible();
    await expect(page.getByRole("button", { name: "Create backup" })).toBeDisabled();
    // The mock finishes the restore after a few polls; the banner disappears.
    await expect(page.locator("[data-banner=restoring]")).toBeHidden({ timeout: 20_000 });
  });

  // AC: SPEC-0006 AC-30
  test("delete with the confirmation dialog, Escape returns the focus", async ({ page }) => {
    await page.goto(`${BACKUPS}?mock=servers`);
    // TASK-0303: delete sits in the row menu; Escape returns the focus to the menu button.
    const more = page.getByRole("button", { name: "More actions for Before the 1.21 update" });
    const openDelete = async () => {
      await more.focus();
      await page.keyboard.press("Enter");
      await page.getByRole("menuitem", { name: "Delete" }).focus();
      await page.keyboard.press("Enter");
    };
    await openDelete();
    await expect(page.getByRole("alertdialog")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(more).toBeFocused();
    await openDelete();
    await page.getByRole("alertdialog").getByRole("button", { name: "Delete backup" }).focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("heading", { name: "Before the 1.21 update" })).toBeHidden();
  });
});
