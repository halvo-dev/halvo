// TASK-0320 (docs/design/patterns.md, "Card rows" and "Pages that share
// tabs"): cards side by side end at one bottom edge, and the tab bar of a tab
// group stays at the same height when the tab changes. Measured at the three
// reference viewports (density rule 1); screenshots are attachments.
// Task: TASK-0320 AC-01
// Task: TASK-0320 AC-02
// Task: TASK-0320 AC-03
import { expect, type Page, test } from "@playwright/test";

const VIEWPORTS = [
  { width: 1440, height: 900 },
  { width: 1280, height: 800 },
  { width: 390, height: 844 },
] as const;

const LOBBY = "/servers/srv_01jd0000000000000000000001";
const NODE = "/admin/nodes/node_01jd0000000000000000000001";

async function settle(page: Page) {
  await expect(page.locator("[aria-busy=true]")).toHaveCount(0);
  await page.evaluate(() => document.fonts.ready);
}

/**
 * Every `.card-row` on the page: its items grouped by their top edge (one
 * visual row), and per group the bottom edge of each item's card. A wrapper
 * (a column of cards, an anchor) counts with its last card, found down the
 * chain of last children. Returns the rows whose bottoms differ by more than 1 px, and
 * how many rows hold at least two cards side by side.
 */
async function cardRows(page: Page) {
  return page.evaluate(() => {
    const ragged: string[] = [];
    let sideBySide = 0;
    for (const row of document.querySelectorAll<HTMLElement>(".card-row")) {
      if (row.offsetParent === null) continue;
      const groups = new Map<number, { label: string; bottom: number }[]>();
      for (const item of row.children) {
        if (!(item instanceof HTMLElement) || item.offsetParent === null) continue;
        const box = item.getBoundingClientRect();
        if (box.height === 0) continue;
        // Down the last-child chain to the visible card (a column, an anchor around it).
        let card: Element = item;
        while (
          !card.matches("[data-slot=card], section, [role=region]") &&
          card.lastElementChild !== null
        ) {
          card = card.lastElementChild;
        }
        const label = (item.querySelector("h2, h3")?.textContent ?? item.textContent ?? "").slice(
          0,
          40,
        );
        const top = Math.round(box.top);
        const group = groups.get(top) ?? [];
        group.push({ label, bottom: card.getBoundingClientRect().bottom });
        groups.set(top, group);
      }
      for (const group of groups.values()) {
        if (group.length < 2) continue;
        sideBySide += 1;
        const bottoms = group.map((entry) => entry.bottom);
        if (Math.max(...bottoms) - Math.min(...bottoms) > 1) {
          ragged.push(
            group.map((entry) => `${entry.label} @${entry.bottom.toFixed(1)}`).join(" | "),
          );
        }
      }
    }
    return { ragged, sideBySide };
  });
}

const CARD_PAGES = [
  { name: "dashboard", path: "/admin?mock=servers", sideBySide: true },
  // Full-width panels below each other, like the panel's own settings: no cards side by side.
  { name: "server-settings", path: `${LOBBY}/settings?mock=servers`, sideBySide: false },
  { name: "startup", path: `${LOBBY}/startup?mock=servers`, sideBySide: true },
  { name: "node-overview", path: `${NODE}?mock=servers`, sideBySide: true },
  // One column of rows beside the list of sections, like the panel settings (TASK-0640).
  { name: "node-settings", path: `${NODE}?tab=settings&mock=servers`, sideBySide: false },
  { name: "account-security", path: "/account/security?mock=servers", sideBySide: true },
  // The mail server form is much longer than the cards beside it: no shared edge there.
  { name: "mail-settings", path: "/admin/settings/mail?mock=servers", sideBySide: false },
  { name: "role-new", path: "/admin/roles/new?mock=servers", sideBySide: true },
  { name: "mount-new", path: "/admin/mounts/new?mock=transfers", sideBySide: true },
] as const;

for (const viewport of VIEWPORTS) {
  test.describe(`card rows at ${viewport.width}×${viewport.height}`, () => {
    test.use({ viewport });

    for (const target of CARD_PAGES) {
      test(`${target.name}: cards in one row share the bottom edge`, async ({ page }, testInfo) => {
        await page.goto(target.path);
        await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
        await settle(page);
        const { ragged, sideBySide } = await cardRows(page);
        const shot = testInfo.outputPath(`${target.name}-${viewport.width}.png`);
        await page.screenshot({ path: shot, fullPage: true });
        await testInfo.attach(`${target.name}-${viewport.width}.png`, { path: shot });
        expect(ragged).toEqual([]);
        // Two columns from 1280 px: the rows really put cards side by side there.
        if (target.sideBySide && viewport.width >= 1280) expect(sideBySide).toBeGreaterThan(0);
      });
    }
  });
}

/** Tab groups whose pages each bring their own header: the tab bar must not move. */
const TAB_GROUPS = [
  {
    name: "backups",
    nav: "Backup sections",
    paths: [
      "/admin/backups",
      "/admin/backups/targets",
      "/admin/backups/suspicious",
      "/admin/backups/recovery",
    ],
  },
  {
    name: "databases",
    nav: "Database sections",
    paths: ["/admin/database-hosts", "/admin/database-hosts/orphaned"],
  },
  {
    name: "settings",
    nav: "Settings sections",
    paths: ["/admin/settings", "/admin/settings/mail", "/admin/settings/banners"],
  },
  {
    name: "account",
    nav: "Account sections",
    paths: [
      "/account",
      "/account/preferences",
      "/account/security",
      "/account/api-keys",
      "/account/ssh-keys",
      "/account/activity",
    ],
  },
] as const;

for (const viewport of VIEWPORTS) {
  test.describe(`tab bars at ${viewport.width}×${viewport.height}`, () => {
    test.use({ viewport });

    for (const group of TAB_GROUPS) {
      test(`${group.name}: the tab bar stays at one height on every tab`, async ({
        page,
      }, testInfo) => {
        const positions: string[] = [];
        for (const path of group.paths) {
          await page.goto(`${path}?mock=servers`);
          const nav = page.getByRole("navigation", { name: group.nav });
          await expect(nav).toBeVisible();
          await settle(page);
          const box = await nav.boundingBox();
          expect(box).not.toBeNull();
          positions.push(`${path}: ${box?.y.toFixed(1)}`);
          if (group.name === "backups") {
            const name = `${group.name}${path.replaceAll("/", "-")}-${viewport.width}.png`;
            const shot = testInfo.outputPath(name);
            await page.screenshot({ path: shot });
            await testInfo.attach(name, { path: shot });
          }
        }
        const first = positions[0]?.split(": ")[1];
        expect(positions, "tab bar y per page").toEqual(
          group.paths.map((path) => `${path}: ${first}`),
        );
      });
    }
  });
}

/** Detail pages with `AdminTabs`: one header for every tab, switched by clicking a tab. */
const ADMIN_TAB_PAGES = [
  {
    name: "node",
    path: `${NODE}?mock=servers`,
    list: "Sections of this node",
    tabs: ["Overview", "Ports", "Servers", "Settings"],
  },
  {
    name: "egg-editor",
    path: "/admin/eggs/egg_01jd0000000000000000000002?mock=servers",
    list: "Egg sections",
    tabs: undefined,
  },
] as const;

for (const viewport of VIEWPORTS) {
  test.describe(`admin tabs at ${viewport.width}×${viewport.height}`, () => {
    test.use({ viewport });

    for (const target of ADMIN_TAB_PAGES) {
      test(`${target.name}: the tablist stays at one height on every tab`, async ({ page }) => {
        await page.goto(target.path);
        const list = page.getByRole("tablist", { name: target.list });
        await expect(list).toBeVisible();
        await settle(page);
        const names =
          target.tabs ?? (await list.getByRole("tab").allInnerTexts()).map((text) => text.trim());
        const positions: number[] = [];
        for (const name of names) {
          await list.getByRole("tab", { name, exact: true }).click();
          await expect(list.getByRole("tab", { name, exact: true })).toHaveAttribute(
            "aria-selected",
            "true",
          );
          await settle(page);
          // Measured in the document, so a scrolled page does not count.
          positions.push(
            await list.evaluate((element) => element.getBoundingClientRect().top + window.scrollY),
          );
        }
        expect(new Set(positions.map((y) => y.toFixed(1))).size, `${positions}`).toBe(1);
      });
    }
  });
}

// TASK-0435: the admin server page is part of the one server page; its tab
// row (links, not a tablist) stays at one height on every tab too.
for (const viewport of VIEWPORTS) {
  test.describe(`server tabs at ${viewport.width}×${viewport.height}`, () => {
    test.use({ viewport });

    test("server: the tab row stays at one height on every tab", async ({ page }) => {
      const tabs = ["Files", "Backups", "Schedules", "Startup", "Settings"];
      const positions: number[] = [];
      for (const tab of tabs) {
        await page.goto(
          `/servers/srv_01jd0000000000000000000001/${tab === "Files" ? "files" : tab.toLowerCase()}?mock=servers`,
        );
        const row = page.getByRole("navigation", { name: "Server sections" });
        await expect(row.getByRole("link", { name: tab, exact: true })).toHaveAttribute(
          "aria-current",
          "page",
        );
        await settle(page);
        positions.push(
          await row.evaluate((element) => element.getBoundingClientRect().top + window.scrollY),
        );
      }
      expect(new Set(positions.map((y) => y.toFixed(1))).size, `${positions}`).toBe(1);
    });
  });
}

test.describe("tab group descriptions at 1280×800", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  // Rule 2: one line under the tabs; longer help sits in the info popover.
  test("every tab's description is one line", async ({ page }) => {
    const paths = TAB_GROUPS.flatMap((group) => group.paths);
    for (const path of paths) {
      await page.goto(`${path}?mock=servers`);
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await settle(page);
      const description = page.locator("[data-slot=page-header-intro] p");
      if ((await description.count()) === 0) continue;
      const lines = await description.evaluate((element) => {
        const style = getComputedStyle(element);
        return Math.round(
          element.getBoundingClientRect().height / Number.parseFloat(style.lineHeight),
        );
      });
      expect(lines, path).toBe(1);
    }
  });
});
