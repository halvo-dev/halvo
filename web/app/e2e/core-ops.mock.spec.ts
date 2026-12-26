// SPEC-0005 AC-35 (W part, TASK-0045): axe on every new page and dialog in both
// color schemes, reflow at 320 CSS px with long German text, and the delete,
// invite and permission dialogs with the keyboard only.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";

const SERVER = "/servers/srv_01jd0000000000000000000001";
const ADMIN_SERVER = "/admin/servers/srv_01jd0000000000000000000001";
const NODE_ALLOCATIONS = "/admin/nodes/node_01jd0000000000000000000001/allocations";

interface PageState {
  name: string;
  open: (page: Page) => Promise<void>;
}

const states: PageState[] = [
  {
    name: "network page",
    open: async (page) => {
      await page.goto(`${SERVER}/network?mock=servers`);
      await expect(page.getByText("Primary", { exact: true })).toBeVisible();
    },
  },
  {
    name: "subusers page with the invite dialog",
    open: async (page) => {
      await page.goto(`${SERVER}/subusers?mock=servers`);
      await page.getByRole("button", { name: "Invite a subuser" }).click();
      await expect(page.getByRole("dialog")).toBeVisible();
    },
  },
  {
    name: "subusers page as a subuser",
    open: async (page) => {
      await page.goto(`${SERVER}/subusers?mock=subuser`);
      await expect(page.getByRole("region", { name: "Your access" })).toBeVisible();
    },
  },
  {
    name: "startup page",
    open: async (page) => {
      await page.goto(`${SERVER}/startup?mock=servers`);
      await expect(page.getByRole("region", { name: "Variables" })).toBeVisible();
    },
  },
  {
    name: "settings page",
    open: async (page) => {
      await page.goto(`${SERVER}/settings?mock=servers`);
      await expect(page.getByRole("textbox", { name: "Description" })).toBeVisible();
    },
  },
  {
    name: "suspended server",
    open: async (page) => {
      await page.goto(`${SERVER}?mock=suspended`);
      await expect(page.getByText("This server is suspended")).toBeVisible();
    },
  },
  {
    name: "kill dialog",
    open: async (page) => {
      await page.goto(`${SERVER}?mock=servers`);
      // TASK-0292 (P-02): kill sits in the power group's overflow menu.
      await page.getByRole("button", { name: "More server actions" }).click();
      await page.getByRole("menuitem", { name: "Kill" }).click();
      await expect(page.getByRole("alertdialog")).toBeVisible();
    },
  },
  {
    name: "admin server list",
    open: async (page) => {
      await page.goto("/admin/servers?mock=servers");
      await expect(page.getByRole("link", { name: "Lobby" })).toBeVisible();
    },
  },
  {
    name: "admin server page with the delete dialog",
    open: async (page) => {
      // TASK-0435: the old address opens the settings tab with the admin sections.
      await page.goto(`${ADMIN_SERVER}?mock=servers`);
      await expect(page.getByRole("region", { name: "Owner and external ID" })).toBeVisible();
      await page.getByRole("button", { name: "Delete server" }).click();
      await expect(page.getByRole("alertdialog")).toBeVisible();
    },
  },
  {
    name: "node allocations page",
    open: async (page) => {
      await page.goto(`${NODE_ALLOCATIONS}?mock=servers`);
      await expect(page.getByRole("table", { name: "Ports of node-1" })).toBeVisible();
    },
  },
];

for (const colorScheme of ["light", "dark"] as const) {
  for (const state of states) {
    // AC: SPEC-0005 AC-35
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
    [`${SERVER}/network?mock=servers`, "Primär"],
    [`${SERVER}/subusers?mock=servers`, /moderatorin\.fuer/],
    [`${SERVER}/startup?mock=servers`, "Variablen"],
    [`${SERVER}/settings?mock=servers`, "Name und Beschreibung"],
    [`${SERVER}?mock=suspended`, "Dieser Server ist gesperrt"],
    ["/admin/servers?mock=servers", /Survival-Weltenbummler/],
    [`${ADMIN_SERVER}?tab=lifecycle&mock=servers`, "Status und Löschen"],
    [`${NODE_ALLOCATIONS}?mock=servers`, "Ports anlegen"],
    [
      "/admin/nodes/node_01jd0000000000000000000001?tab=servers&mock=servers",
      "Server auf diesem Knoten",
    ],
  ];
  for (const [path, text] of pages) {
    // AC: SPEC-0005 AC-35
    test(`no horizontal scroll: ${path}`, async ({ page }) => {
      await page.goto(path);
      await expect(page.getByText(text).first()).toBeVisible();
      await expectNoHorizontalScroll(page);
    });
  }
});

test.describe("keyboard only (AC-35 W)", () => {
  // AC: SPEC-0005 AC-35
  test("invite a subuser through the dialog", async ({ page }) => {
    await page.goto(`${SERVER}/subusers?mock=servers`);
    const trigger = page.getByRole("button", { name: "Invite a subuser" });
    await trigger.focus();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog", { name: "Invite a subuser to Lobby" });
    await expect(dialog.getByLabel("Email address")).toBeFocused();
    await page.keyboard.type("neu@example.com");
    await page.keyboard.press("Tab");
    // TASK-0294 (P-03): the presets come first; Space picks "View only".
    const preset = dialog.getByRole("button", { name: "View only" });
    await expect(preset).toBeFocused();
    await page.keyboard.press("Space");
    await expect(preset).toHaveAttribute("aria-pressed", "true");
    await dialog.getByRole("button", { name: "Invite" }).focus();
    await page.keyboard.press("Enter");
    await expect(dialog).toBeHidden();
    await expect(page.getByText("neu@example.com", { exact: true })).toBeVisible();
    await expect(trigger).toBeFocused();
  });

  // AC: SPEC-0005 AC-35
  test("edit permissions; Escape closes and returns focus", async ({ page }) => {
    await page.goto(`${SERVER}/subusers?mock=servers`);
    // TASK-0298: the row menu opens the dialog; the focus returns to the menu button.
    const trigger = page.getByRole("button", { name: "Actions for player@example.com" });
    await trigger.focus();
    await page.keyboard.press("Enter");
    await page.getByRole("menuitem", { name: "Edit permissions" }).click();
    await expect(page.getByRole("dialog")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog")).toBeHidden();
    await expect(trigger).toBeFocused();
  });

  // AC: SPEC-0005 AC-35
  test("delete a server with force", async ({ page }) => {
    const id = "srv_01jd0000000000000000000003";
    await page.goto(`/admin/servers/${id}?tab=lifecycle&mock=servers`);
    const trigger = page.getByRole("button", { name: "Delete server" });
    await trigger.focus();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("alertdialog", { name: "Delete Creative?" });
    await expect(dialog).toBeVisible();
    await dialog.getByLabel("Force the deletion").focus();
    await page.keyboard.press("Space");
    await dialog.getByRole("button", { name: "Force delete" }).focus();
    // The client API hides the server at once (D32); the page must still show
    // the state of the deletion after that answer.
    const hidden = page.waitForResponse(
      (response) =>
        response.url().endsWith(`/api/client/servers/${id}`) && response.status() === 404,
    );
    await page.keyboard.press("Enter");
    await expect(dialog).toBeHidden();
    await hidden;
    await expect(page.getByText("Force-deleted, node cleanup pending").first()).toBeVisible();
    await expect(page.getByRole("heading", { level: 1, name: "Creative" })).toBeVisible();
  });

  // AC: SPEC-0005 AC-35
  test("the subuser sees only what their keys allow", async ({ page }) => {
    await page.goto(`${SERVER}?mock=subuser`);
    // TASK-0322: the header no longer repeats the access level; the page is
    // loaded once its one h1 (the breadcrumb's server name) is there.
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
    const tabs = page.getByRole("navigation", { name: "Server sections" });
    await expect(tabs.getByRole("link", { name: "Files" })).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Start" })).toHaveCount(0);
  });
});
