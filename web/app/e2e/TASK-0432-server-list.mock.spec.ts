import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";

// TASK-0432: one server table for one, three and twelve servers (mock
// scenarios `servers-one`, `servers`, `servers-many`) on `/servers` and
// `/admin/servers`. The mock's reports are sampled at its FIXED_NOW, so the
// clock is pinned there to see them as fresh.

const FIXED_NOW = new Date("2026-11-23T10:00:00Z");

const SCENARIOS = [
  { scenario: "servers-one", count: 1, roomy: "roomy" },
  { scenario: "servers", count: 3, roomy: "roomy" },
  { scenario: "servers-many", count: 12, roomy: "compact" },
] as const;

// Alpenglow: the server first, with its address under the name; "Usage" is the
// one usage column of a narrow table and hidden on a wide one.
const CLIENT_HEADS = [
  "Server",
  "Status",
  "Node",
  "CPU",
  "Memory",
  "Disk",
  "Uptime",
  "Usage",
  "Actions",
];

interface Box {
  x: number;
  y: number;
  width: number;
  height: number;
}

interface Geometry {
  strip: Box | null;
  table: Box | null;
  heads: Box[];
  rows: Box[];
  shift: number;
}

/**
 * Holds the list request (`/api/client/servers`, `/api/application/servers`)
 * and the admin filters' options (nodes, eggs) until the test calls
 * `window.__releaseList()`, and records layout shifts.
 * The panel's API client calls `window.fetch`, which the in-page mock answers.
 */
async function holdList(page: Page) {
  await page.addInitScript(() => {
    let release: () => void = () => undefined;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    const record = { shift: 0 };
    Object.assign(window, { __releaseList: () => release(), __shift: record });
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries() as (PerformanceEntry & {
        value: number;
        hadRecentInput: boolean;
      })[]) {
        if (!entry.hadRecentInput) record.shift += entry.value;
      }
    }).observe({ type: "layout-shift", buffered: true });
    const original = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const raw = input instanceof Request ? input.url : String(input);
      const path = new URL(raw, window.location.href).pathname;
      // TASK-0480: the admin toolbar's node and egg options arrive with the
      // list, so a late answer cannot hide a toolbar that grows on arrival.
      const held = [
        "/api/client/servers",
        "/api/application/servers",
        "/api/application/nodes",
        "/api/application/eggs",
      ];
      if (held.includes(path)) await gate;
      return original(input, init);
    };
  });
}

/** The boxes of the summary strip, the table, its visible heads and rows. */
async function geometry(page: Page, rowSelector: string): Promise<Geometry> {
  return page.evaluate((selector) => {
    const box = (element: Element | null) => {
      if (element === null) return null;
      const rect = element.getBoundingClientRect();
      return { x: rect.x, y: rect.y, width: rect.width, height: rect.height };
    };
    const visible = (element: Element) => element.getBoundingClientRect().width > 0;
    return {
      strip: box(document.querySelector("[data-summary-strip]")),
      table: box(document.querySelector("[data-slot=table-frame]")),
      heads: [...document.querySelectorAll("thead th")].filter(visible).map((head) => {
        const rect = head.getBoundingClientRect();
        return { x: rect.x, y: rect.y, width: rect.width, height: rect.height };
      }),
      rows: [...document.querySelectorAll(selector)].map((row) => {
        const rect = row.getBoundingClientRect();
        return { x: rect.x, y: rect.y, width: rect.width, height: rect.height };
      }),
      shift: (window as unknown as { __shift: { shift: number } }).__shift.shift,
    };
  }, rowSelector);
}

function expectSameBox(actual: Box | null | undefined, expected: Box | null | undefined) {
  expect(actual).not.toBeNull();
  expect(expected).not.toBeNull();
  for (const key of ["x", "y", "width", "height"] as const) {
    expect(Math.abs((actual?.[key] ?? 0) - (expected?.[key] ?? -100))).toBeLessThanOrEqual(1);
  }
}

async function open(page: Page, path: string) {
  await page.clock.setFixedTime(FIXED_NOW);
  await page.goto(path);
  await expect(page.getByRole("region", { name: "Summary" })).toBeVisible();
}

async function headTexts(page: Page): Promise<string[]> {
  return page.locator("thead th").allTextContents();
}

for (const { scenario, count, roomy } of SCENARIOS) {
  test.describe(`/servers with ${count} server(s)`, () => {
    // Task: TASK-0432 AC-01, AC-04
    for (const scheme of ["dark", "light"] as const) {
      test(`one table, fixed summary and rail pass axe in ${scheme}`, async ({ page }) => {
        await page.emulateMedia({ colorScheme: scheme });
        await page.setViewportSize({ width: 1440, height: 900 });
        await open(page, `/servers?mock=${scenario}`);
        await expect(page.locator("[data-server-row]")).toHaveCount(count);
        await expect(page.getByRole("table", { name: "Servers" })).toHaveAttribute(
          "data-server-table",
          roomy,
        );
        await expect(page.locator("[data-server-card]")).toHaveCount(0);
        expect(await headTexts(page)).toEqual(CLIENT_HEADS);
        for (const tone of ["running", "starting", "installing", "error", "offline"]) {
          await expect(page.locator(`[data-summary="${tone}"] dd`)).toBeVisible();
        }
        await waitForAnimations(page);
        await expectNoAxeViolations(page);
      });
    }

    // Task: TASK-0432 AC-01
    for (const width of [390, 320]) {
      test(`stacks the same rows at ${width} px without a sideways scroll`, async ({ page }) => {
        await page.setViewportSize({ width, height: 844 });
        await open(page, `/servers?mock=${scenario}`);
        await expect(page.locator("[data-server-row]")).toHaveCount(count);
        const first = page.locator("[data-server-row]").first();
        await expect(first.locator('[data-slot="state-label"]:visible').first()).toBeVisible();
        await expect(first.locator('[data-usage="critical"]:visible')).toHaveCount(1);
        await expect(first.locator("[data-row-menu]")).toBeVisible();
        await expectNoHorizontalScroll(page);
        await waitForAnimations(page);
        await expectNoAxeViolations(page);
      });
    }
  });
}

// Task: TASK-0432 AC-02
test("a pending start keeps the focus on its button and the row says what happened", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await open(page, "/servers?mock=servers-many");
  const row = page.locator('[data-server-row="srv_01jd0000000000000000000002"]');
  const actions = row.getByRole("group", { name: /^Actions for Survival/ });
  await row.getByRole("link", { name: /^Survival-Weltenbummler/ }).focus();
  // Name, then the address's copy button (under the name), then the group.
  await page.keyboard.press("Tab");
  await expect(row.getByRole("button", { name: /^Copy the address of Survival/ })).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(actions.getByRole("link", { name: "Console" })).toBeFocused();
  await waitForAnimations(page);
  // The group shows while the row holds the focus.
  expect(
    await actions.evaluate((node) => getComputedStyle(node.parentElement as Element).opacity),
  ).toBe("1");
  await page.keyboard.press("Tab");
  const start = actions.getByRole("button", { name: "Start" });
  await expect(start).toBeFocused();
  const power = page.waitForRequest(
    (request) => request.method() === "POST" && request.url().endsWith("/power"),
  );
  await page.keyboard.press("Enter");
  expect((await power).postDataJSON()).toEqual({ action: "start" });
  // Never `disabled`: the focus stays on the toggle (now Stop or still Start).
  await expect(page.locator("body")).not.toBeFocused();
  await expect(actions.locator("[data-power]")).toBeFocused();
  const status = row.locator("[data-power-status]");
  await expect(status).toHaveAttribute("role", "status");
  await expect(status).toHaveText(/Start command sent …|Sending the start command …|Running now\./);
  await expect(status).toHaveText("Running now.", { timeout: 20_000 });
  await expect(row.locator('[data-state="running"]').first()).toBeVisible();
});

// Task: TASK-0432 AC-02
test("the row menu offers the same actions", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await open(page, "/servers?mock=servers");
  await page.getByRole("button", { name: "More actions for Lobby" }).click();
  await expect(page.getByRole("menuitem", { name: "Open console" })).toBeVisible();
  await expect(page.getByRole("menuitem", { name: "Stop" })).toBeVisible();
  await expect(page.getByRole("menuitem", { name: "Open files" })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("button", { name: "More actions for Lobby" })).toBeFocused();
});

// Task: TASK-0432 AC-03
test("advisories are one flag and one muted line, no boxed tags", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await open(page, "/servers?mock=servers");
  await expect(page.locator("tbody [data-badge]")).toHaveCount(0);
  const flagged = page
    .locator("[data-server-row]")
    .filter({ has: page.locator("[data-advisories]") });
  await expect(flagged.first().locator("[data-row-flag]")).toHaveCount(1);
});

test("a phone row has one short line for its advisories and the full text in its menu", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await open(page, "/servers?mock=servers");
  const row = page
    .locator("[data-server-row]")
    .filter({ has: page.locator("[data-advisories]") })
    .first();
  const short = row.locator("[data-advisories-short]");
  await expect(short).toHaveText("2 notices");
  expect((await short.boundingBox())?.height).toBeLessThanOrEqual(20);
  // Still in the row for screen readers, in full.
  await expect(row.locator("[data-advisories]")).toContainText("Unlimited disk");
  await row.getByRole("button", { name: /^More actions for/ }).click();
  const full = page.getByRole("menu").locator("[data-menu-advisories]");
  await expect(full).toBeVisible();
  await expect(full).toContainText("Restart required: RAM, JVM settings");
  await expect(full).toContainText("Unlimited disk — only the node reserve protects the host");
  await waitForAnimations(page);
  await expectNoAxeViolations(page);
});

test.describe("column widths in German", () => {
  test.use({ locale: "de-DE" });

  for (const { path, width } of [
    { path: "/servers", width: 1280 },
    { path: "/servers", width: 1440 },
    { path: "/servers", width: 1600 },
    { path: "/servers", width: 1920 },
    { path: "/admin/servers", width: 1280 },
    { path: "/admin/servers", width: 1440 },
  ]) {
    test(`every state stays on one line in ${path} at ${width} px`, async ({ page }) => {
      await page.setViewportSize({ width, height: 900 });
      await page.goto(`${path}?mock=servers-many`);
      await expect(page.locator("[data-server-row]")).toHaveCount(12);
      const pills = page.locator('[data-server-row] [data-variant="pill"]');
      // The longest state too, whether or not the scenario has it.
      const heights = await pills.evaluateAll(
        (nodes, longest) => {
          const label = nodes[0]?.lastElementChild;
          if (longest !== undefined && label) label.textContent = longest;
          return nodes.map((node) => node.getBoundingClientRect().height);
        },
        path === "/servers" ? "Einrichtung fehlgeschlagen" : "Status unbekannt",
      );
      expect(heights).toHaveLength(12);
      for (const height of heights) expect(height).toBeLessThanOrEqual(30);
    });
  }

  for (const width of [1024, 1280, 1440]) {
    test(`the server ID stays on one line in the admin list at ${width} px`, async ({ page }) => {
      await page.setViewportSize({ width, height: 900 });
      await page.goto("/admin/servers?mock=servers-many");
      await expect(page.locator("[data-server-row]")).toHaveCount(12);
      await page.evaluate(() => document.fonts.ready);
      const ids = await page
        .locator("[data-server-row] .font-mono")
        .evaluateAll((nodes) =>
          nodes.map((node) => ({ text: node.textContent, lines: node.getClientRects().length })),
        );
      expect(ids).toHaveLength(12);
      for (const id of ids) {
        expect(id.text).toMatch(/^srv_[0-9a-z]{26}$/);
        expect(id.lines).toBe(1);
      }
    });
  }
});

test.describe("on a touch screen", () => {
  test.use({ hasTouch: true, isMobile: true });

  test("the search field is as high as its button", async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await open(page, "/servers?mock=servers");
    const search = page.getByRole("search");
    expect((await search.getByRole("searchbox").boundingBox())?.height).toBe(44);
    expect((await search.getByRole("button", { name: "Search" }).boundingBox())?.height).toBe(44);
  });
});

// Task: TASK-0432 AC-05
test("the tip can be dismissed and stays dismissed", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await open(page, "/servers?mock=servers");
  const rail = page.getByRole("complementary", { name: "About these servers" });
  await rail.getByRole("button", { name: "Dismiss tip" }).click();
  await expect(rail.getByRole("region", { name: "Tip" })).toHaveCount(0);
  await expect(rail).toBeFocused();
  await page.reload();
  await expect(page.getByRole("region", { name: "Summary" })).toBeVisible();
  await expect(rail.getByRole("region", { name: "Tip" })).toHaveCount(0);
});

// Task: TASK-0432 AC-06
for (const { scenario, count } of SCENARIOS) {
  for (const scheme of ["dark", "light"] as const) {
    test(`/admin/servers with ${count} server(s) uses the same table in ${scheme}`, async ({
      page,
    }) => {
      await page.emulateMedia({ colorScheme: scheme });
      await page.setViewportSize({ width: 1440, height: 900 });
      await open(page, `/admin/servers?mock=${scenario}`);
      await expect(page.locator("[data-server-row]")).toHaveCount(count);
      await expect(page.locator("[data-server-card]")).toHaveCount(0);
      expect(await headTexts(page)).toEqual([
        "Server",
        "Status",
        "Address",
        "Node",
        "Owner",
        "Actions",
      ]);
      await waitForAnimations(page);
      await expectNoAxeViolations(page);
    });
  }
}

// Task: TASK-0432 AC-06
test("/admin/servers reflows at 320 px without a sideways scroll", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 844 });
  await open(page, "/admin/servers?mock=servers-many");
  await expect(page.locator("[data-server-row]")).toHaveCount(12);
  await expectNoHorizontalScroll(page);
});

// Task: TASK-0432 AC-01
// The second load draws the remembered shape: the skeleton has the loaded
// list's rows, row kind and summary variant, so nothing moves on arrival.
const LOAD_CASES = [
  { path: "/servers?mock=servers-one", count: 1, who: "owner" },
  { path: "/servers?mock=servers", count: 3, who: "owner" },
  { path: "/servers?mock=servers-many", count: 12, who: "owner" },
  { path: "/servers?mock=subuser", count: 1, who: "subuser" },
  { path: "/admin/servers?mock=servers-many", count: 12, who: "admin" },
] as const;

for (const { path, count, who } of LOAD_CASES) {
  for (const width of [1440, 390, 320]) {
    test(`loads ${count} server(s) as ${who} at ${width} px without moving the list`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height: 900 });
      await page.clock.setFixedTime(FIXED_NOW);
      // First visit: the list remembers its shape for this browser.
      await page.goto(path);
      await expect(page.locator("[data-server-row]")).toHaveCount(count);
      await holdList(page);
      await page.reload();
      const skeleton = page.locator('[data-server-table="skeleton"]');
      await expect(skeleton).toBeVisible();
      await expect(page.locator("[data-skeleton-row]")).toHaveCount(count);
      const before = await geometry(page, "[data-skeleton-row]");
      await page.evaluate(() =>
        (window as unknown as { __releaseList: () => void }).__releaseList(),
      );
      await expect(page.locator("[data-server-row]")).toHaveCount(count);
      await waitForAnimations(page);
      const after = await geometry(page, "[data-server-row]");
      // Alpenglow: the strip follows the table. It keeps its size and its
      // distance to the table, which may grow by the notices of later rows.
      const below = (shape: Geometry): Box | null =>
        shape.strip === null || shape.table === null
          ? null
          : { ...shape.strip, y: shape.strip.y - (shape.table.y + shape.table.height) };
      expectSameBox(below(before), below(after));
      // The table starts where it started; its height grows only by the
      // notices and long names of later rows, which the skeleton cannot know.
      expect(Math.abs((before.table?.y ?? 0) - (after.table?.y ?? -100))).toBeLessThanOrEqual(1);
      expect(
        Math.abs((before.table?.width ?? 0) - (after.table?.width ?? -100)),
      ).toBeLessThanOrEqual(1);
      expect(before.heads.length).toBe(after.heads.length);
      before.heads.forEach((head, index) => {
        expect(Math.abs(head.x - (after.heads[index]?.x ?? -100))).toBeLessThanOrEqual(1);
        expect(Math.abs(head.width - (after.heads[index]?.width ?? -100))).toBeLessThanOrEqual(1);
      });
      // The first row starts in place; on the client list (no notices in these
      // fixtures) it also has the skeleton row's height.
      expect(Math.abs((before.rows[0]?.y ?? 0) - (after.rows[0]?.y ?? -100))).toBeLessThanOrEqual(
        1,
      );
      if (who !== "admin") expectSameBox(before.rows[0], after.rows[0]);
      // The sum of all shifts bounds the CLS (largest session window) from above.
      expect(after.shift).toBeLessThan(0.1);
      test
        .info()
        .annotations.push({ type: "cls", description: `${who} ${count} ${width}: ${after.shift}` });
    });
  }
}

// Task: TASK-0432 AC-02
test.describe("touch screens", () => {
  test.use({ hasTouch: true, isMobile: true, viewport: { width: 390, height: 844 } });

  // Phones: the row menu has them, so a list of servers fits on the screen.
  for (const width of [390, 320]) {
    test(`has the quick actions in the row menu at ${width} px`, async ({ page }) => {
      await page.setViewportSize({ width, height: 844 });
      await open(page, "/servers?mock=servers");
      const row = page.locator('[data-server-row="srv_01jd0000000000000000000001"]');
      expect((await row.boundingBox())?.height ?? 0).toBeLessThanOrEqual(90);
      const trigger = row.locator("[data-row-menu]");
      expect((await trigger.boundingBox())?.height ?? 0).toBeGreaterThanOrEqual(44);
      await trigger.click();
      await expect(page.getByRole("menu")).toBeVisible();
      await waitForAnimations(page);
      for (const name of ["Open console", "Stop", "Open files"]) {
        const item = page.getByRole("menuitem", { name, exact: true });
        await expect(item).toBeVisible();
        expect((await item.boundingBox())?.height ?? 0).toBeGreaterThanOrEqual(44);
      }
      await page.keyboard.press("Escape");
      await expectNoHorizontalScroll(page);
      await waitForAnimations(page);
      await expectNoAxeViolations(page);
    });
  }

  for (const width of [1024, 768]) {
    test(`keeps the quick actions visible in each row at ${width} px`, async ({ page }) => {
      await page.setViewportSize({ width, height: 844 });
      await open(page, "/servers?mock=servers");
      expect(await page.evaluate(() => matchMedia("(pointer: coarse)").matches)).toBe(true);
      const row = page.locator('[data-server-row="srv_01jd0000000000000000000001"]');
      const group = row.getByRole("group", { name: /^Actions for Lobby/ });
      for (const name of ["Console", "Files"]) {
        const link = group.getByRole("link", { name });
        await expect(link).toBeVisible();
        expect((await link.boundingBox())?.height ?? 0).toBeGreaterThanOrEqual(44);
      }
      await expect(group.getByRole("button", { name: "Stop" })).toBeVisible();
      await expect(row.locator("[data-row-menu]")).toBeVisible();
      await expectNoHorizontalScroll(page);
      await waitForAnimations(page);
      await expectNoAxeViolations(page);
    });
  }
});

// Task: TASK-0432 AC-01
// Task: TASK-0441 AC-01
// Density rules 1 and 9, measured with the German long-text fixture at 1280x800.
// TASK-0441 (coordinator decision 2026-12-05): the eight-row target was a
// TASK-0432 AC, not a density rule. Since TASK-0439 the list shows the complete
// unlimited warning (SPEC-0004 AC-53, one wording everywhere), so a row with two
// advisories may cost a line: compact rows (no advisory, a one-line name) stay
// at most 56 px, and at least seven rows of the twelve are fully visible.
test.describe("density in German", () => {
  test.use({ locale: "de-DE" });

  test("compact rows and at least seven rows of the twelve-server list at 1280x800", async ({
    page,
  }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.clock.setFixedTime(FIXED_NOW);
    await page.goto("/servers?mock=servers-many");
    await expect(page.getByRole("region", { name: "Zusammenfassung" })).toBeVisible();
    await expect(page.locator("[data-server-row]")).toHaveCount(12);
    await waitForAnimations(page);
    const measured = await page.evaluate(() => {
      const rows = [...document.querySelectorAll("[data-server-row]")];
      return {
        rows: rows.filter((row) => row.getBoundingClientRect().bottom <= window.innerHeight).length,
        plainHeights: rows
          // A long name may wrap (no truncation); compact means one name line.
          .filter(
            (row) =>
              row.querySelector("[data-advisories]") === null &&
              (row.querySelector("a")?.getBoundingClientRect().height ?? 0) <= 24,
          )
          .map((row) => Math.round(row.getBoundingClientRect().height)),
        ratio: document.documentElement.scrollHeight / window.innerHeight,
      };
    });
    expect(measured.plainHeights.length).toBeGreaterThan(0);
    for (const height of measured.plainHeights) expect(height).toBeLessThanOrEqual(56);
    expect(measured.rows).toBeGreaterThanOrEqual(7);
    test.info().annotations.push({ type: "density", description: JSON.stringify(measured) });
  });
});
