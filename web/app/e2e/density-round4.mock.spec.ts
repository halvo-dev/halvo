// TASK-0313 (docs/design/density-and-layout.md, density round 4): the egg
// editor in tabs linked by ?tab= with one save bar, the create-server form
// with its limits behind a disclosure, the flat usage strip on the server
// overview and the admin databases tab without a card around the table.
// Keyboard, focus, reflow at 320 CSS px and axe in light and dark.
// Task: TASK-0313 AC-01
// Task: TASK-0313 AC-02
// Task: TASK-0313 AC-03
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";

const PAPER = "/admin/eggs/egg_01jd0000000000000000000002";
const NEW_EGG = "/admin/eggs/new";
const CREATE = "/admin/servers/new";
const LOBBY = "/servers/srv_01jd0000000000000000000001";
const ADMIN_DATABASES = "/admin/servers/srv_01jd0000000000000000000001?tab=databases";

async function open(page: Page, path: string) {
  await page.goto(`${path}${path.includes("?") ? "&" : "?"}mock=servers`);
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  await expect(page.locator("[aria-busy=true]")).toHaveCount(0);
}

test.describe("egg editor tabs at 1280×800", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  test("the tabs work by keyboard, follow ?tab= and keep one save bar in view", async ({
    page,
  }) => {
    await open(page, PAPER);
    const tabs = page.getByRole("tablist", { name: "Egg sections" });
    const general = tabs.getByRole("tab", { name: "General" });
    await expect(general).toHaveAttribute("aria-selected", "true");
    // The first tab fits the viewport with the whole save button (rule 1).
    await expect(page.getByRole("button", { name: "Save changes" })).toBeInViewport({ ratio: 1 });

    await general.focus();
    await page.keyboard.press("ArrowRight");
    const startup = tabs.getByRole("tab", { name: "Startup and images" });
    await expect(startup).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/[?&]tab=startup/);
    await expect(page.getByRole("region", { name: "Images" })).toBeVisible();
    await expect(page.getByRole("region", { name: "General" })).toBeHidden();

    // An edit makes the one save bar stick to the viewport and say so.
    const program = page.getByRole("region", { name: "Startup" }).getByLabel("Program").first();
    await program.fill("/bin/sh");
    await expect(startup).toHaveAccessibleName("Startup and images (unsaved)");
    const bar = page.locator("[data-save-row][data-dirty=true]");
    await expect(bar).toContainText("Unsaved changes");
    await page.mouse.wheel(0, 4000);
    await expect(bar).toBeInViewport();
    await expect(page.getByRole("button", { name: "Save changes" })).toHaveCount(1);

    // A failed save on another tab opens the tab with the error; the summary
    // link focuses the field.
    await tabs.getByRole("tab", { name: "Variables" }).click();
    await expect(page).toHaveURL(/[?&]tab=variables/);
    await page.getByRole("button", { name: "Save changes" }).click();
    await expect(page).toHaveURL(/[?&]tab=startup/);
    await expect(startup).toHaveAccessibleName(/^Startup and images \(1 error\)/);
    await page.getByRole("link", { name: "/startup/0/argv/0" }).click();
    await expect(program).toBeFocused();
    await expect(program).toHaveAttribute("aria-invalid", "true");
  });

  test("a deep link opens its tab on the new-egg page", async ({ page }) => {
    await open(page, `${NEW_EGG}?tab=install`);
    await expect(page.getByRole("tab", { name: "Install" })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    await expect(page.getByRole("region", { name: "Install" })).toBeVisible();
  });
});

test.describe("create server at 1280×800", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  test("the limits sit behind a disclosure that an error opens", async ({ page }) => {
    await open(page, CREATE);
    const limits = page.locator("[data-optional]");
    const backup = page.getByLabel("Backup limit");
    await expect(backup).toBeHidden();
    // The summary rail keeps the one primary action in view.
    await expect(page.getByRole("button", { name: "Create server" })).toBeInViewport();

    const summary = limits.locator("summary");
    await summary.focus();
    await page.keyboard.press("Enter");
    await expect(backup).toBeVisible();
    await backup.fill("5000");
    await summary.focus();
    await page.keyboard.press("Enter");
    await expect(backup).toBeHidden();

    await page.getByRole("textbox", { name: "Name", exact: true }).fill("Limits");
    const node = page.getByLabel("Node", { exact: true });
    await expect(node.locator("option").nth(1)).toBeAttached();
    await node.selectOption({ index: 1 });
    await page.getByRole("button", { name: "Create server" }).click();
    await expect(backup).toBeVisible();
    await expect(backup).toBeFocused();
    await expect(backup).toHaveAttribute("aria-invalid", "true");
  });
});

test.describe("no card in a card at 1280×800", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  test("the usage readings are one row of tiles without a card around them", async ({ page }) => {
    await open(page, LOBBY);
    const charts = page.locator("[data-live-charts]");
    await expect(charts.locator("[data-usage]").first()).toBeVisible();
    const tiles = await charts.locator("[data-usage]").evaluateAll((elements) =>
      elements.map((element) => ({
        border: getComputedStyle(element).borderTopWidth,
        top: Math.round(element.getBoundingClientRect().top),
      })),
    );
    expect(tiles).toHaveLength(4);
    expect(tiles.every((tile) => tile.border === "1px" && tile.top === tiles[0]?.top)).toBe(true);
    // The tiles are the only cards: nothing between them and the page draws another.
    const around = await charts.evaluate((element) => {
      const widths: string[] = [];
      for (let at: Element | null = element; at !== null && at.tagName !== "MAIN"; ) {
        widths.push(getComputedStyle(at).borderTopWidth);
        at = at.parentElement;
      }
      return widths;
    });
    expect(around.every((width) => width === "0px")).toBe(true);
  });

  test("the admin databases tab shows the table without a card around it", async ({ page }) => {
    await open(page, ADMIN_DATABASES);
    const section = page.getByRole("region", { name: "Databases" });
    await expect(section.getByRole("table")).toBeVisible();
    await expect(section.locator("xpath=ancestor-or-self::*[@data-slot='card']")).toHaveCount(0);
    // One primary action in the heading row.
    await expect(section.getByRole("button", { name: "Create database" })).toBeVisible();
  });
});

const TARGETS = [
  { name: "egg editor", path: PAPER },
  { name: "egg editor startup tab", path: `${PAPER}?tab=startup` },
  { name: "new egg", path: NEW_EGG },
  { name: "create server", path: CREATE },
  { name: "server overview", path: LOBBY },
  { name: "admin databases tab", path: ADMIN_DATABASES },
] as const;

test.describe("reflow at 320 CSS px", () => {
  test.use({ viewport: { width: 320, height: 640 } });
  for (const target of TARGETS) {
    test(`no horizontal scroll: ${target.name}`, async ({ page }) => {
      await open(page, target.path);
      await expectNoHorizontalScroll(page);
    });
  }
});

test.describe("axe", () => {
  for (const colorScheme of ["light", "dark"] as const) {
    for (const target of TARGETS) {
      test(`axe: ${target.name} (${colorScheme})`, async ({ page }) => {
        await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
        await open(page, target.path);
        await expectNoAxeViolations(page);
      });
    }
  }
});
