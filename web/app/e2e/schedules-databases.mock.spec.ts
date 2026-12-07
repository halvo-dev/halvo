// SPEC-0007 AC-15 and AC-26 (W part), TASK-0065 AC-1 and AC-3: axe on every
// new schedule and database page and dialog in both color schemes, reflow at
// 320 CSS px with long German text, and the create, preview, password and
// delete flows with the keyboard only. TASK-0311: schedules, databases and
// database hosts are table rows with an expansion and a row menu.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { pressButton } from "./helpers";

const SERVER = "/servers/srv_01jd0000000000000000000001";
const SCHEDULES = `${SERVER}/schedules`;
const DATABASES = `${SERVER}/databases`;
const HOSTS = "/admin/database-hosts";

/** Opens a row menu and chooses an item, with the keyboard only. */
async function pressMenuItem(page: Page, row: string, item: string): Promise<void> {
  await pressButton(page, `More actions for ${row}`);
  const entry = page.getByRole("menuitem", { name: item, exact: true });
  await expect(entry).toBeVisible();
  await entry.focus();
  await page.keyboard.press("Enter");
}

interface PageState {
  name: string;
  open: (page: Page) => Promise<void>;
}

const states: PageState[] = [
  {
    name: "schedules page with every state",
    open: async (page) => {
      await page.goto(`${SCHEDULES}?mock=servers`);
      await expect(page.getByRole("table", { name: "Schedules of Lobby" })).toBeVisible();
    },
  },
  {
    name: "schedules page with an expanded row and its run history",
    open: async (page) => {
      await page.goto(`${SCHEDULES}?mock=servers`);
      await page.getByRole("button", { name: "Details of Nightly restart" }).click();
      await expect(page.getByRole("list", { name: "Runs of Nightly restart" })).toBeVisible();
    },
  },
  {
    name: "schedule dialog with tasks and the preview",
    open: async (page) => {
      await page.goto(`${SCHEDULES}?mock=servers`);
      // TASK-0303: edit sits in the row menu.
      await page.getByRole("button", { name: "More actions for Nightly restart" }).click();
      await page.getByRole("menuitem", { name: "Edit" }).click();
      const dialog = page.getByRole("dialog");
      await expect(dialog.locator("[data-preview=runs] time")).toHaveCount(5);
    },
  },
  {
    name: "schedules page empty",
    open: async (page) => {
      await page.goto("/servers/srv_01jd0000000000000000000002/schedules?mock=servers");
      await expect(page.getByText("No schedules yet")).toBeVisible();
    },
  },
  {
    name: "databases page with every state",
    open: async (page) => {
      await page.goto(`${DATABASES}?mock=servers`);
      await expect(page.getByRole("table", { name: "Databases of Lobby" })).toBeVisible();
    },
  },
  {
    name: "databases page with a shown password",
    open: async (page) => {
      await page.goto(`${DATABASES}?mock=servers`);
      await page.getByRole("button", { name: "Show password: sq3h7k2mf_luckperms" }).click();
      await expect(page.locator("[data-password]")).toBeVisible();
    },
  },
  {
    name: "database create dialog",
    open: async (page) => {
      await page.goto(`${DATABASES}?mock=servers`);
      await page.getByRole("button", { name: "Create database" }).click();
      await expect(page.getByRole("dialog")).toBeVisible();
    },
  },
  {
    name: "databases turned off without a host",
    open: async (page) => {
      await page.goto("/servers/srv_01jd0000000000000000000002/databases?mock=databases-unset");
      await expect(page.getByText("No database host is set up")).toBeVisible();
    },
  },
  {
    name: "database hosts",
    open: async (page) => {
      await page.goto(`${HOSTS}?mock=servers`);
      await expect(page.getByRole("table", { name: "Database hosts" })).toBeVisible();
      // The expansion holds the TLS warning and every setting.
      await page.getByRole("button", { name: "Details of MariaDB auf Knoten 1" }).click();
      await expect(page.locator("[data-warning=tls-disabled]")).toBeVisible();
    },
  },
  {
    name: "database host dialog",
    open: async (page) => {
      await page.goto(`${HOSTS}?mock=servers`);
      await page.getByRole("button", { name: "Edit MariaDB auf Knoten 1" }).click();
      await expect(page.getByRole("dialog").getByLabel("Local IP address")).toBeVisible();
    },
  },
  {
    name: "orphaned databases",
    open: async (page) => {
      await page.goto(`${HOSTS}/orphaned?mock=servers`);
      await expect(
        page.getByRole("article", { name: "s7x9w2k4p_altes_hub_netzwerk_statistiken" }),
      ).toBeVisible();
    },
  },
  {
    name: "admin server page databases",
    open: async (page) => {
      await page.goto("/admin/servers/srv_01jd0000000000000000000001?tab=databases&mock=servers");
      await expect(page.getByRole("region", { name: "Databases", exact: true })).toBeVisible();
      await expect(
        page
          .getByRole("region", { name: "Databases", exact: true })
          .getByRole("table", { name: "Databases of Lobby" }),
      ).toBeVisible();
    },
  },
];

for (const colorScheme of ["light", "dark"] as const) {
  for (const state of states) {
    // AC: SPEC-0007 AC-15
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
    [`${SCHEDULES}?mock=servers`, /Stündliche Sicherung der Hauptwelt/],
    [`${DATABASES}?mock=servers`, "sq3h7k2mf_coreprotect_weltenbummler_archiv_2026"],
    [
      "/servers/srv_01jd0000000000000000000002/databases?mock=databases-unset",
      "Kein Datenbank-Host eingerichtet",
    ],
    [`${HOSTS}?mock=servers`, /Externer MySQL-Cluster/],
    [`${HOSTS}/orphaned?mock=servers`, /Altes-Hub-Netzwerk/],
  ];
  for (const [path, text] of pages) {
    // AC: SPEC-0007 AC-15
    test(`no horizontal scroll: ${path}`, async ({ page }) => {
      await page.goto(path);
      await expect(page.getByText(text).first()).toBeVisible();
      await expectNoHorizontalScroll(page);
    });
  }

  // AC: SPEC-0007 AC-15
  test("no horizontal scroll in the schedule, database and host dialogs", async ({ page }) => {
    await page.goto(`${SCHEDULES}?mock=servers`);
    // TASK-0303: edit sits in the row menu.
    await page.getByRole("button", { name: "Weitere Aktionen für Nightly restart" }).click();
    await page.getByRole("menuitem", { name: "Bearbeiten" }).click();
    await expect(page.getByRole("dialog").locator("[data-preview=runs] time")).toHaveCount(5);
    await expectNoHorizontalScroll(page);
    await page.goto(`${DATABASES}?mock=servers`);
    await page.getByRole("button", { name: "Datenbank anlegen" }).click();
    await expect(page.getByRole("dialog")).toBeVisible();
    await expectNoHorizontalScroll(page);
    await page.goto(`${HOSTS}?mock=servers`);
    await page.getByRole("button", { name: "Host hinzufügen" }).click();
    await page
      .getByRole("dialog")
      .getByRole("button", { name: "Container-Zugriff hinzufügen" })
      .click();
    await expectNoHorizontalScroll(page);
  });
});

test.describe("keyboard only", () => {
  // AC: SPEC-0007 AC-15
  test("create a schedule with a preset, the preview and a task; focus returns", async ({
    page,
  }) => {
    await page.goto(`${SCHEDULES}?mock=servers`);
    await expect(page.getByRole("table", { name: "Schedules of Lobby" })).toBeVisible();
    await pressButton(page, "Create schedule");
    const dialog = page.getByRole("dialog", { name: "Create a schedule" });
    await expect(dialog.getByLabel("Name")).toBeFocused();
    await page.keyboard.type("Tastatur-Zeitplan");
    await page.keyboard.press("Tab");
    await expect(dialog.getByLabel("Preset")).toBeFocused();
    await dialog.getByLabel("Preset").selectOption("every-15-minutes");
    await expect(dialog.getByLabel("Cron expression")).toHaveValue("*/15 * * * *");
    // AC-26: the unsaved expression is previewed by the panel.
    await expect(dialog.locator("[data-preview=runs] time")).toHaveCount(5);
    await dialog.getByRole("button", { name: "Add task" }).focus();
    await page.keyboard.press("Enter");
    await expect(dialog.getByLabel("Action")).toBeFocused();
    await dialog.getByLabel("Console command").focus();
    await page.keyboard.type("save-all");
    await dialog.getByRole("button", { name: "Create schedule" }).focus();
    await page.keyboard.press("Enter");
    await expect(dialog).toBeHidden();
    await expect(page.getByRole("button", { name: "Create schedule" })).toBeFocused();
    await expect(page.getByRole("rowheader", { name: /^Tastatur-Zeitplan/ })).toBeVisible();
  });

  // AC: SPEC-0007 AC-15
  test("show the password, rotate with confirmation, Escape returns the focus", async ({
    page,
  }) => {
    await page.goto(`${DATABASES}?mock=servers`);
    await pressButton(page, "Show password: sq3h7k2mf_luckperms");
    await expect(page.locator("[data-password]")).toBeVisible();
    await pressButton(page, "Hide password: sq3h7k2mf_luckperms");
    await expect(page.locator("[data-password]")).toHaveCount(0);
    await pressMenuItem(page, "sq3h7k2mf_luckperms", "Change password");
    await expect(page.getByRole("alertdialog")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(
      page.getByRole("button", { name: "More actions for sq3h7k2mf_luckperms" }),
    ).toBeFocused();
    await pressMenuItem(page, "sq3h7k2mf_luckperms", "Change password");
    await page.getByRole("alertdialog").getByRole("button", { name: "Change password" }).focus();
    await page.keyboard.press("Enter");
    // The mock finishes the rotation after a few polls; the database is ready again.
    const row = page
      .getByRole("row")
      .filter({ has: page.getByRole("rowheader", { name: /^sq3h7k2mf_luckperms/ }) });
    await expect(row.locator("[data-database-state=ready]")).toBeVisible({ timeout: 15_000 });
  });

  // AC: SPEC-0007 AC-15
  test("create and delete a database", async ({ page }) => {
    await page.goto(`${DATABASES}?mock=servers`);
    await pressButton(page, "Create database");
    const dialog = page.getByRole("dialog");
    await expect(dialog.getByLabel("Name")).toBeFocused();
    await page.keyboard.type("tastatur");
    await dialog.getByRole("button", { name: "Create database" }).focus();
    await page.keyboard.press("Enter");
    await expect(dialog).toBeHidden();
    const heading = page.getByRole("rowheader", { name: /^sq3h7k2mf_tastatur/ });
    await expect(heading).toBeVisible();
    const row = page.getByRole("row").filter({ has: heading });
    await expect(row.locator("[data-database-state=ready]")).toBeVisible({ timeout: 15_000 });
    await pressMenuItem(page, "sq3h7k2mf_tastatur", "Delete");
    await page.getByRole("alertdialog").getByRole("button", { name: "Delete database" }).focus();
    await page.keyboard.press("Enter");
    await expect(heading).toBeHidden({ timeout: 15_000 });
  });
});
