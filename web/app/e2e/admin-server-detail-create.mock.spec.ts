// TASK-0293 (page audit P-10): the admin server detail (TASK-0435: now the
// admin sections of the one server page; dirty save row, danger zone) and
// the create page (grouped sections, sticky summary with the node's capacity
// after creation). Keyboard, axe in light and dark, reflow at 320 CSS px with
// German text, and optional screenshots (HALVO_SHOTS_DIR).
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";

const DETAIL = "/admin/servers/srv_01jd0000000000000000000001?mock=servers";
const CREATE = "/admin/servers/new?mock=servers";
const SHOTS = process.env.HALVO_SHOTS_DIR;

async function openDetail(page: Page) {
  await page.goto(DETAIL);
  await expect(page.locator("[data-admin-server-overview]")).toBeVisible();
}

async function openCreateWithNode(page: Page) {
  await page.goto(CREATE);
  const node = page.getByLabel(/^(Node|Knoten)$/);
  await expect(node.locator("option").nth(1)).toBeAttached();
  await node.selectOption({ index: 1 });
  await expect(page.locator("[data-capacity]").first()).toBeVisible();
}

// TASK-0435: the admin server detail is part of the one server page; the old
// address redirects to its settings tab with the admin sections open.
test.describe("admin server detail", () => {
  test("the placement facts name node and owner without raw IDs", async ({ page }) => {
    await openDetail(page);
    await expect(page).toHaveURL(/\/servers\/srv_01jd0000000000000000000001\/settings/);
    const facts = page.getByRole("region", { name: "Placement and ownership" });
    await expect(facts.getByRole("link", { name: "node-1" })).toBeVisible();
    await expect(page.getByRole("region", { name: "About this server" })).toContainText(
      "203.0.113.5:25565",
    );
    await expect(facts).not.toContainText("usr_01jd");
    await expect(facts).not.toContainText("srv_01jd");
  });

  // Task: TASK-0304 AC-03, TASK-0435 AC-01
  test("old deep links land on the tab that holds the section", async ({ page }) => {
    await page.goto("/admin/servers/srv_01jd0000000000000000000001?tab=ports&mock=servers");
    await expect(page).toHaveURL(
      /\/servers\/srv_01jd0000000000000000000001\/network.*#server-ports$/,
    );
    await expect(page.getByRole("region", { name: "Allocations" })).toBeVisible();
    await page.goto("/admin/servers/srv_01jd0000000000000000000001?tab=startup&mock=servers");
    await expect(page).toHaveURL(/\/startup.*#server-startup$/);
    await expect(page.getByRole("region", { name: "Resources and limits" })).toBeVisible();
  });

  test("an edited admin form pins its save row while it is in view", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 700 });
    await openDetail(page);
    const external = page.getByRole("textbox", { name: "External ID" });
    const saved = await external.inputValue();
    await external.fill("billing-7");
    const row = page.locator("#server-details [data-save-row]");
    await expect(row).toHaveAttribute("data-dirty", "true");
    await expect(row.getByRole("button", { name: "Save details" })).toBeInViewport();
    await external.fill(saved);
    await expect(row).not.toHaveAttribute("data-dirty", "true");
  });

  test("suspend, transfer and delete live in the danger zone", async ({ page }) => {
    await page.goto(`${DETAIL}&tab=lifecycle`);
    const zone = page.locator("[data-danger-zone]");
    await expect(zone.getByRole("heading", { name: "Lifecycle", level: 2 })).toBeVisible();
    await expect(zone.getByRole("button", { name: "Delete server" })).toBeVisible();
    await expect(zone.getByRole("region", { name: "Transfer" })).toBeVisible();
  });

  test("raw install data stays behind a disclosure", async ({ page }) => {
    await openDetail(page);
    const install = page.getByRole("region", { name: "Install" });
    const details = install.locator("details", { hasText: "Technical details" });
    await expect(details.locator("code").first()).toBeHidden();
    await details.locator("summary").focus();
    await page.keyboard.press("Enter");
    await expect(details.locator("code").first()).toBeVisible();
  });
});

test.describe("create server", () => {
  test("the summary follows the form and holds the create button", async ({ page }) => {
    await openCreateWithNode(page);
    const summary = page.getByRole("complementary", { name: "Summary" });
    await expect(summary.getByRole("button", { name: "Create server" })).toBeVisible();
    await expect(summary).toContainText("1 GiB");
    await page.getByLabel(/^RAM \(container/).fill("4096");
    await expect(summary).toContainText("4 GiB");
    // TASK-0313: the limits sit behind a closed disclosure.
    await page.locator("[data-optional] summary").click();
    await page.getByLabel("Backup limit").fill("3");
    await expect(summary.locator("dd").filter({ hasText: /^3$/ })).toBeVisible();
    // Sticky next to the form at desktop width.
    await page.getByLabel("Database limit").scrollIntoViewIfNeeded();
    await expect(summary.getByRole("button", { name: "Create server" })).toBeInViewport();
  });

  test("the summary explains a missing node", async ({ page }) => {
    await page.goto(CREATE);
    await expect(page.getByRole("complementary", { name: "Summary" })).toContainText(
      "Select a node to see what it has left after this server.",
    );
  });
});

const states: { name: string; open: (page: Page) => Promise<void> }[] = [
  { name: "detail", open: openDetail },
  {
    name: "detail with unsaved details",
    open: async (page) => {
      await openDetail(page);
      await page.getByRole("textbox", { name: "External ID" }).fill("billing-7");
      await expect(page.locator("#server-details [data-dirty=true]")).toBeVisible();
    },
  },
  { name: "create with a node", open: openCreateWithNode },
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

  test("detail: no horizontal scroll, the tabs scroll in one row", async ({ page }) => {
    await page.goto(DETAIL);
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
    const list = page.getByRole("navigation", { name: "Serverbereiche" }).getByRole("list");
    await expect(list).toBeVisible();
    // One row: every tab has the same top edge.
    const tops = await list
      .getByRole("listitem")
      .evaluateAll((tabs) => tabs.map((tab) => Math.round(tab.getBoundingClientRect().top)));
    expect(new Set(tops).size).toBe(1);
    await expectNoHorizontalScroll(page);
  });

  test("create: no horizontal scroll", async ({ page }) => {
    await page.goto(CREATE);
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
    await expectNoHorizontalScroll(page);
  });
});

test.describe("screenshots", () => {
  test.skip(SHOTS === undefined, "set HALVO_SHOTS_DIR to write the review screenshots");
  test.use({ locale: "de-DE" });

  for (const colorScheme of ["dark", "light"] as const) {
    for (const width of [1440, 390]) {
      test(`detail and create at ${width} (${colorScheme})`, async ({ page }) => {
        await page.setViewportSize({ width, height: 900 });
        await page.emulateMedia({ colorScheme });
        await openDetail(page);
        await page.screenshot({
          path: `${SHOTS}/admin-server-detail-${width}-${colorScheme}.png`,
          fullPage: true,
        });
        await openCreateWithNode(page);
        await page.screenshot({
          path: `${SHOTS}/admin-server-new-${width}-${colorScheme}.png`,
          fullPage: true,
        });
      });
    }
  }
});
