// TASK-0303 (docs/design/density-and-layout.md): the user-side server pages
// after the density pass. Per page: the viewport budget at 1280×800 (header
// and tabs in the first 240 px, the primary task in view), the scroll ratio at
// the three reference viewports as an attachment, axe in light and dark, the
// row menus by keyboard with the focus returning from their dialogs, reflow at
// 320 CSS px, and no clipped text under the pseudo-locale en-XA.
// Task: TASK-0303 AC-01
// Task: TASK-0303 AC-02
// Task: TASK-0303 AC-03
import { expect, type Page, test } from "@playwright/test";
import {
  expectNoAxeViolations,
  expectNoAxeViolationsWithOpenMenu,
  expectNoHorizontalScroll,
} from "./axe";
import { truncatedTexts } from "./layout";

const LOBBY = "/servers/srv_01jd0000000000000000000001";

const PAGES = [
  { name: "overview", path: LOBBY, ready: "Console" },
  { name: "files", path: `${LOBBY}/files?path=.`, ready: undefined },
  { name: "backups", path: `${LOBBY}/backups`, ready: "Backups" },
  { name: "schedules", path: `${LOBBY}/schedules`, ready: "Schedules" },
  { name: "databases", path: `${LOBBY}/databases`, ready: "Databases" },
  { name: "network", path: `${LOBBY}/network`, ready: undefined },
  { name: "subusers", path: `${LOBBY}/subusers`, ready: undefined },
  { name: "startup", path: `${LOBBY}/startup`, ready: "Variables" },
  { name: "settings", path: `${LOBBY}/settings`, ready: undefined },
  { name: "activity", path: `${LOBBY}/activity`, ready: undefined },
] as const;

async function open(page: Page, path: string, ready: string | undefined) {
  await page.goto(`${path}${path.includes("?") ? "&" : "?"}mock=servers`);
  await expect(page.getByRole("heading", { level: 1, name: "Lobby" })).toBeVisible();
  if (ready !== undefined) {
    await expect(page.getByRole("heading", { level: 2, name: ready }).first()).toBeVisible();
  }
  await expect(page.locator("[aria-busy=true]")).toHaveCount(0);
}

async function scrollRatio(page: Page): Promise<number> {
  return page.evaluate(() => document.documentElement.scrollHeight / window.innerHeight);
}

test.describe("viewport budget at 1280×800 (rule 1)", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  for (const target of PAGES) {
    test(`${target.name}: header and tabs in the first 240 px`, async ({ page }, testInfo) => {
      await open(page, target.path, target.ready);
      const tabs = await page.getByRole("navigation", { name: "Server sections" }).boundingBox();
      expect(tabs).not.toBeNull();
      if (tabs !== null) expect(tabs.y + tabs.height).toBeLessThanOrEqual(240);
      await testInfo.attach(`scroll-ratio-${target.name}-1280`, {
        body: String((await scrollRatio(page)).toFixed(2)),
        contentType: "text/plain",
      });
    });
  }

  test("overview: state, power actions and the console start in view", async ({ page }) => {
    await open(page, LOBBY, "Console");
    await expect(page.getByRole("button", { name: "Stop" })).toBeInViewport();
    await expect(page.getByRole("region", { name: "Console output" })).toBeInViewport();
    // The SFTP host and port repeat the address; they wait behind a disclosure.
    const connect = page.getByRole("region", { name: "Connect" });
    await expect(connect.getByText("Host", { exact: true })).toBeHidden();
  });

  test("schedules and backups: the row actions sit beside the item", async ({ page }) => {
    for (const [path, name] of [
      [`${LOBBY}/schedules`, "Nightly restart"],
      [`${LOBBY}/backups`, "Before the 1.21 update"],
    ] as const) {
      await page.goto(`${path}?mock=servers`);
      // TASK-0306/0311: backups and schedules are table rows; the name is the row header.
      const heading = page
        .getByRole("rowheader", { name: new RegExp(`^${name}`) })
        .locator(path.endsWith("/backups") ? "[data-backup-name]" : "[data-schedule-name]");
      const more = page.getByRole("button", { name: `More actions for ${name}` });
      const headingBox = await heading.boundingBox();
      const moreBox = await more.boundingBox();
      expect(headingBox).not.toBeNull();
      expect(moreBox).not.toBeNull();
      if (headingBox !== null && moreBox !== null) {
        expect(moreBox.x).toBeGreaterThan(headingBox.x + headingBox.width);
        expect(Math.abs(moreBox.y - headingBox.y)).toBeLessThan(24);
      }
    }
  });

  test("startup: image and command beside the variables (rule 3)", async ({ page }) => {
    await open(page, `${LOBBY}/startup`, "Variables");
    const image = await page.getByRole("heading", { name: "Image and command" }).boundingBox();
    const variables = await page.getByRole("heading", { name: "Variables" }).boundingBox();
    expect(image).not.toBeNull();
    expect(variables).not.toBeNull();
    if (image !== null && variables !== null) {
      expect(variables.x).toBeGreaterThan(image.x + 200);
      expect(Math.abs(variables.y - image.y)).toBeLessThan(4);
    }
  });

  test("files: rows are at most 40 px on a fine pointer (rule 4)", async ({ page }) => {
    await open(page, `${LOBBY}/files?path=.`, undefined);
    const row = page.getByRole("row").filter({ hasText: "server.properties" });
    const box = await row.boundingBox();
    expect(box).not.toBeNull();
    if (box !== null) expect(box.height).toBeLessThanOrEqual(41);
  });
});

test.describe("scroll ratio at the reference viewports (rule 9)", () => {
  for (const [width, height] of [
    [1440, 900],
    [390, 844],
  ] as const) {
    test.describe(`${width}×${height}`, () => {
      test.use({ viewport: { width, height } });
      test("records the ratio of every page", async ({ page }, testInfo) => {
        const ratios: string[] = [];
        for (const target of PAGES) {
          await open(page, target.path, target.ready);
          ratios.push(`${target.name} ${(await scrollRatio(page)).toFixed(2)}`);
        }
        await testInfo.attach(`scroll-ratios-${width}`, {
          body: ratios.join("\n"),
          contentType: "text/plain",
        });
      });
    });
  }
});

test.describe("accessibility", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  for (const colorScheme of ["light", "dark"] as const) {
    for (const target of PAGES) {
      if (target.name === "overview") continue; // server-overview.mock.spec.ts
      test(`axe: ${target.name} (${colorScheme})`, async ({ page }) => {
        await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
        await open(page, target.path, target.ready);
        await expectNoAxeViolations(page);
      });
    }
    test(`axe: the schedule row menu open (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
      await open(page, `${LOBBY}/schedules`, "Schedules");
      await page.getByRole("button", { name: "More actions for Nightly restart" }).click();
      await expect(page.getByRole("menu")).toBeVisible();
      await expectNoAxeViolationsWithOpenMenu(page);
    });
  }

  test("keyboard: edit a schedule from its row menu, Escape returns the focus", async ({
    page,
  }) => {
    await open(page, `${LOBBY}/schedules`, "Schedules");
    const more = page.getByRole("button", { name: "More actions for Nightly restart" });
    await more.focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("menuitem").first()).toBeFocused();
    await page.getByRole("menuitem", { name: "Edit" }).focus();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog", { name: "Edit Nightly restart" });
    await expect(dialog).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(more).toBeFocused();
  });

  test("keyboard: rename a backup from its row menu, Escape returns the focus", async ({
    page,
  }) => {
    await open(page, `${LOBBY}/backups`, "Backups");
    const more = page.getByRole("button", { name: "More actions for Before the 1.21 update" });
    await more.focus();
    await page.keyboard.press("Enter");
    await page.getByRole("menuitem", { name: "Rename or lock" }).focus();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog", { name: "Edit Before the 1.21 update" });
    await expect(dialog.getByLabel("Name")).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(more).toBeFocused();
  });
});

test.describe("reflow at 320 CSS px", () => {
  test.use({ viewport: { width: 320, height: 720 } });
  for (const target of PAGES) {
    test(`${target.name} has no horizontal scroll`, async ({ page }) => {
      await open(page, target.path, target.ready);
      await expectNoHorizontalScroll(page);
    });
  }
});

test.describe("long text under en-XA", () => {
  test.use({ viewport: { width: 1280, height: 800 }, locale: "en-XA" });
  for (const target of PAGES) {
    test(`${target.name} clips no text`, async ({ page }) => {
      await page.goto(`${target.path}${target.path.includes("?") ? "&" : "?"}mock=servers`);
      await expect(page.locator("h1")).toBeVisible();
      await expect(page.locator("[aria-busy=true]")).toHaveCount(0);
      expect(await truncatedTexts(page)).toEqual([]);
    });
  }
});
