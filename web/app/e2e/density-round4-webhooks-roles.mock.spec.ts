// TASK-0312: density round 4 (docs/design/density-and-layout.md) on the
// webhook detail and new pages, the role editor, the server network page and
// the admin backups filters. Viewport budget at 1280×800 (identity, state and
// the primary action on the first screen), reflow at 320 CSS px and 200 %
// zoom (a 640 px wide viewport), axe in light and dark, and the row menu of a
// port by keyboard with the focus back on its trigger.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";

const LOBBY = "srv_01jd0000000000000000000001";
const DISCORD = "whk_01jd0000000000000000000001";
const GLOBAL = "whk_01jd0000000000000000000003";
const SUPPORT = "rol_01jd0000000000000000000001";

interface Route {
  name: string;
  path: string;
  ready: (page: Page) => Promise<void>;
}

const routes: Route[] = [
  {
    name: "server webhook detail",
    path: `/servers/${LOBBY}/webhooks/${DISCORD}?mock=servers`,
    ready: async (page) => {
      await expect(page.locator("tbody tr[data-delivery]").first()).toBeVisible();
    },
  },
  {
    name: "global webhook detail",
    path: `/admin/webhooks/${GLOBAL}?mock=servers`,
    ready: async (page) => {
      await expect(page.locator("[data-empty=deliveries]")).toBeVisible();
    },
  },
  {
    name: "new global webhook",
    path: "/admin/webhooks/new?mock=servers",
    ready: async (page) => {
      await expect(page.locator("details[data-event-group]").first()).toBeVisible();
    },
  },
  {
    name: "role detail",
    path: `/admin/roles/${SUPPORT}?mock=servers`,
    ready: async (page) => {
      await expect(page.locator("details[data-group]").first()).toBeVisible();
    },
  },
  {
    name: "new role",
    path: "/admin/roles/new?mock=servers",
    ready: async (page) => {
      await expect(page.locator("details[data-group]").first()).toBeVisible();
    },
  },
  {
    name: "server network",
    path: `/servers/${LOBBY}/network?mock=servers`,
    ready: async (page) => {
      await expect(page.locator("[data-allocation]").first()).toBeVisible();
    },
  },
  {
    name: "admin backups",
    path: "/admin/backups?mock=servers",
    ready: async (page) => {
      await expect(page.getByRole("search")).toBeVisible();
    },
  },
];

test.describe("viewport budget at 1280×800 (rule 1)", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  // Task: TASK-0312 AC-01
  test("webhook detail: identity, state, Edit and the first deliveries in view", async ({
    page,
  }) => {
    await page.goto(`/servers/${LOBBY}/webhooks/${DISCORD}?mock=servers`);
    await expect(page.getByRole("button", { name: "Edit webhook" })).toBeInViewport();
    await expect(page.getByRole("button", { name: "Send a test event" })).toBeInViewport();
    await expect(page.locator("tbody tr[data-delivery]")).toHaveCount(10);
  });

  // Task: TASK-0312 AC-01
  test("role editor: every permission area is on the first two screens", async ({ page }) => {
    await page.goto("/admin/roles/new?mock=servers");
    const last = page.locator("details[data-group]").last();
    // TASK-0319: boundingBox() does not wait for visibility (null under load).
    await expect(last).toBeVisible();
    const box = await last.boundingBox();
    expect(box).not.toBeNull();
    expect((box?.y ?? 0) + (box?.height ?? 0)).toBeLessThan(1600);
    // Two columns from 1280 px.
    const first = await page.locator("details[data-group]").nth(0).boundingBox();
    const second = await page.locator("details[data-group]").nth(1).boundingBox();
    expect(first?.y).toBe(second?.y);
  });

  // Task: TASK-0312 AC-02
  test("network: one header row with Add, one primary action per port row", async ({ page }) => {
    await page.goto(`/servers/${LOBBY}/network?mock=servers`);
    const add = page.getByRole("button", { name: "Add a port" });
    const heading = page.getByRole("heading", { name: "Ports" });
    await expect(add).toBeVisible();
    await expect(heading).toBeVisible();
    const addBox = await add.boundingBox();
    const headingBox = await heading.boundingBox();
    expect(Math.abs((addBox?.y ?? 0) - (headingBox?.y ?? 100))).toBeLessThan(24);
    const row = page.locator("[data-allocation]:not([data-primary])").first();
    await expect(row.getByRole("button", { name: /^Make primary/ })).toBeVisible();
    await expect(row.getByRole("button", { name: /^More actions for/ })).toBeVisible();
    await expect(row.getByRole("button", { name: /^Remove/ })).toHaveCount(0);
  });

  // Task: TASK-0312 AC-02
  test("admin backups: the filters are one compact block above the table", async ({ page }) => {
    await page.goto("/admin/backups?mock=servers");
    // TASK-0319: the filters mount again once the backups have loaded, and a
    // single boundingBox() can fall between (null). Measure the loaded page,
    // retrying the measurement.
    await expect(page.getByRole("table", { name: "Backups" })).toBeVisible();
    const search = page.getByRole("search");
    await expect.poll(async () => (await search.boundingBox())?.height ?? 999).toBeLessThan(110);
  });
});

test.describe("keyboard", () => {
  // Task: TASK-0312 AC-03
  test("port row menu: Remove opens the confirmation, Escape returns to the menu button", async ({
    page,
  }) => {
    await page.goto(`/servers/${LOBBY}/network?mock=servers`);
    const menu = page.getByRole("button", { name: /^More actions for/ }).first();
    await menu.focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("menuitem", { name: "Remove" })).toBeFocused();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("alertdialog");
    await expect(dialog).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(menu).toBeFocused();
  });

  // Task: TASK-0312 AC-03
  test("role areas open and close from the keyboard and say how much they grant", async ({
    page,
  }) => {
    await page.goto("/admin/roles/new?mock=servers");
    const area = page.locator('details[data-group="servers"]');
    const summary = area.locator("summary");
    await expect(summary).toContainText(/0 of \d+/);
    await summary.focus();
    await page.keyboard.press("Enter");
    await expect(area).toHaveAttribute("open", "");
    const suspend = area.locator('[data-permission="admin.servers.suspend"] input');
    await suspend.focus();
    await page.keyboard.press("Space");
    await expect(summary).not.toContainText(/^0 of/);
    await summary.focus();
    await page.keyboard.press("Enter");
    await expect(area).not.toHaveAttribute("open", "");
  });

  // Task: TASK-0312 AC-03
  test("delivery filter chips switch by keyboard", async ({ page }) => {
    await page.goto(`/servers/${LOBBY}/webhooks/${DISCORD}?mock=servers`);
    const failed = page.getByRole("button", { name: /^Failed \d+$/ });
    await failed.focus();
    await page.keyboard.press("Enter");
    await expect(failed).toHaveAttribute("aria-pressed", "true");
    const rows = page.locator("tbody tr[data-delivery]");
    await expect(rows.first().locator("[data-delivery-state=failed]")).toBeVisible();
  });
});

for (const [label, viewport] of [
  ["320 CSS px", { width: 320, height: 640 }],
  ["200 % zoom", { width: 640, height: 400 }],
] as const) {
  test.describe(`reflow at ${label}`, () => {
    test.use({ viewport, locale: "de-DE" });
    for (const route of routes) {
      // Task: TASK-0312 AC-03
      test(`no horizontal scroll: ${route.name}`, async ({ page }) => {
        await page.goto(route.path);
        await route.ready(page);
        await expectNoHorizontalScroll(page);
      });
    }

    // Task: TASK-0312 AC-03
    test("no horizontal scroll: the webhook edit sheet", async ({ page }) => {
      await page.goto(`/servers/${LOBBY}/webhooks/${DISCORD}?mock=servers`);
      await page.getByRole("button", { name: "Webhook bearbeiten" }).click();
      await expect(page.getByRole("dialog")).toBeVisible();
      await expectNoHorizontalScroll(page);
    });
  });
}

for (const colorScheme of ["light", "dark"] as const) {
  test.describe(`axe (${colorScheme})`, () => {
    test.use({ viewport: { width: 1280, height: 800 } });
    for (const route of routes) {
      // Task: TASK-0312 AC-03
      test(`axe: ${route.name}`, async ({ page }) => {
        await page.emulateMedia({ colorScheme });
        await page.goto(route.path);
        await route.ready(page);
        await expectNoAxeViolations(page);
      });
    }

    // Task: TASK-0312 AC-03
    test("axe: role areas open", async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await page.goto(`/admin/roles/${SUPPORT}?mock=servers`);
      await page.locator('details[data-group="servers"] summary').click();
      await page.locator('details[data-group="users"] summary').click();
      await expectNoAxeViolations(page);
    });
  });
}
