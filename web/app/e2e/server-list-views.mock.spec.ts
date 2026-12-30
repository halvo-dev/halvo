import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";

// TASK-0587: the ownership tabs, the address/ID search, the servers-per-page
// preference and the card/table toggle of `/servers` with the mock panel.
// `servers-many`: the admin owns all twelve servers; `subuser`: the viewer
// only shares Lobby (203.0.113.5:25565). The reports are sampled at the
// mock's FIXED_NOW, so the clock is pinned there to see them as fresh.

const FIXED_NOW = new Date("2026-11-23T10:00:00Z");
const LOBBY_ID = "srv_01jd0000000000000000000001";
const SURVIVAL_ID = "srv_01jd0000000000000000000002";

async function open(page: Page, path: string) {
  await page.clock.setFixedTime(FIXED_NOW);
  await page.goto(path);
  // A cold mock worker on a busy host can take longer than the default 5 s.
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible({ timeout: 15_000 });
}

const rows = (page: Page) => page.locator("[data-server-row]");
const cards = (page: Page) => page.locator("[data-server-card]");
const toolbar = (page: Page) => page.getByRole("search", { name: "Filter servers" });

async function searchFor(page: Page, text: string) {
  await toolbar(page).getByLabel("Search servers").fill(text);
  await toolbar(page).getByLabel("Search servers").press("Enter");
}

test.describe("ownership tabs (TASK-0587 AC-01)", () => {
  test.beforeEach(async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 1000 });
  });

  // Task: TASK-0587 AC-01
  test("filters by tab, keeps the tab in the URL across a reload and resets", async ({ page }) => {
    await open(page, "/servers?mock=servers-many");
    await expect(rows(page)).toHaveCount(12);
    await expect(toolbar(page).getByRole("button", { name: "All", exact: true })).toHaveAttribute(
      "aria-pressed",
      "true",
    );

    await toolbar(page).getByRole("button", { name: "Mine", exact: true }).click();
    await expect(page).toHaveURL(/[?&]ownership=owner\b/);
    await expect(rows(page)).toHaveCount(12);
    await expect(page.getByText("12 servers match the filters.")).toBeVisible();

    await toolbar(page).getByRole("button", { name: "Shared with me" }).click();
    await expect(page).toHaveURL(/[?&]ownership=others\b/);
    await expect(
      page.getByRole("heading", { name: "No server is shared with you." }),
    ).toBeVisible();
    await expect(rows(page)).toHaveCount(0);

    // The tab survives a reload (the mock keeps its state in this tab).
    await page.reload();
    await expect(
      page.getByRole("heading", { name: "No server is shared with you." }),
    ).toBeVisible();
    await expect(toolbar(page).getByRole("button", { name: "Shared with me" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await waitForAnimations(page);
    await expectNoAxeViolations(page);

    await page.getByRole("button", { name: "Reset filters" }).click();
    await expect(page).not.toHaveURL(/ownership=/);
    await expect(rows(page)).toHaveCount(12);
    await expect(toolbar(page).getByLabel("Search servers")).toBeFocused();
  });

  // Task: TASK-0587 AC-01
  test("splits own and shared servers for a subuser", async ({ page }) => {
    await open(page, "/servers?mock=subuser");
    await expect(rows(page)).toHaveCount(1);
    await toolbar(page).getByRole("button", { name: "Mine", exact: true }).click();
    await expect(page.getByRole("heading", { name: "You do not own any server." })).toBeVisible();
    await toolbar(page).getByRole("button", { name: "Shared with me" }).click();
    await expect(rows(page)).toHaveCount(1);
    await expect(rows(page).getByRole("link", { name: "Lobby" })).toBeVisible();
  });
});

test.describe("address and ID search (TASK-0587 AC-01)", () => {
  test.beforeEach(async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 1000 });
  });

  // Task: TASK-0587 AC-01
  test("finds an own server by address and by ID, with the text in the URL", async ({ page }) => {
    await open(page, "/servers?mock=servers-many");
    await searchFor(page, "203.0.113.7:25570");
    await expect(page).toHaveURL(/[?&]q=203\.0\.113\.7(%3A|:)25570/);
    await expect(rows(page)).toHaveCount(1);
    await expect(rows(page).getByRole("link", { name: "Velocity-Proxy" })).toBeVisible();
    await expect(page.getByText("1 server matches the search.")).toBeVisible();

    await searchFor(page, SURVIVAL_ID);
    await expect(rows(page)).toHaveCount(1);
    await expect(page.locator(`[data-server-row="${SURVIVAL_ID}"]`)).toBeVisible();

    await searchFor(page, "kein-server-heißt-so");
    await expect(
      page.getByRole("heading", { name: "No server matches “kein-server-heißt-so”." }),
    ).toBeVisible();
  });

  // Task: TASK-0587 AC-01
  test("matches a shared server by name only, never by its address", async ({ page }) => {
    await open(page, "/servers?mock=subuser");
    await searchFor(page, "203.0.113.5:25565");
    await expect(page.getByRole("heading", { name: /^No server matches/ })).toBeVisible();
    await searchFor(page, "lob");
    await expect(rows(page)).toHaveCount(1);
  });
});

// Task: TASK-0587 AC-01
test("pages with the account's servers per page", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await open(page, "/servers?mock=servers-many");
  await expect(rows(page)).toHaveCount(12);
  // The preferences page that sets it belongs to another task; the contract's PATCH does it here.
  const status = await page.evaluate(async () => {
    const response = await fetch("/api/client/account", {
      method: "PATCH",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ preferences: { servers_per_page: 5 } }),
    });
    return response.status;
  });
  expect(status).toBe(200);
  // Without `?mock=` the mock keeps its state (and the saved preference).
  await open(page, "/servers");
  await expect(rows(page)).toHaveCount(5);
  const more = page.getByRole("button", { name: "Load more servers" });
  await more.click();
  await expect(rows(page)).toHaveCount(10);
  await more.click();
  await expect(rows(page)).toHaveCount(12);
  await expect(more).toHaveCount(0);
});

test.describe("card and table views (TASK-0587 AC-01, AC-02)", () => {
  // Task: TASK-0587 AC-01
  test("the toggle works by keyboard and the choice follows the account", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 1000 });
    await open(page, "/servers?mock=servers-many");
    await expect(page.getByRole("table", { name: "Servers" })).toBeVisible();
    const toggle = page.getByRole("group", { name: "Layout" });
    await toggle.getByRole("button", { name: "Table" }).focus();
    await page.keyboard.press("Tab");
    await expect(toggle.getByRole("button", { name: "Cards" })).toBeFocused();
    await page.keyboard.press("Space");
    await expect(page.getByRole("list", { name: "Servers" })).toBeVisible();
    await expect(cards(page)).toHaveCount(12);
    await expect(page.getByRole("table", { name: "Servers" })).toHaveCount(0);
    await expect(toggle.getByRole("button", { name: "Cards" })).toBeFocused();
    await expect(toggle.getByRole("button", { name: "Cards" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    // Saved on the account: a new visit opens in cards, the filters still work.
    await open(page, "/servers?ownership=owner");
    await expect(cards(page)).toHaveCount(12);
    await searchFor(page, "Kreativwelt");
    await expect(cards(page)).toHaveCount(1);
  });

  for (const scheme of ["dark", "light"] as const) {
    // Task: TASK-0587 AC-02
    test(`the cards pass axe in ${scheme}`, async ({ page }) => {
      await page.emulateMedia({ colorScheme: scheme });
      await page.setViewportSize({ width: 1440, height: 1000 });
      await open(page, "/servers?mock=servers-many");
      await page.getByRole("button", { name: "Cards" }).click();
      await expect(cards(page)).toHaveCount(12);
      await waitForAnimations(page);
      await expectNoAxeViolations(page);
    });
  }

  // Task: TASK-0587 AC-02
  test("a card shows the facts of its table row", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 1000 });
    await open(page, "/servers?mock=servers-many");
    const row = page.locator(`[data-server-row="${SURVIVAL_ID}"]`);
    // The name of the node comes with a request of its own.
    await expect(row.locator("[data-row-meta]")).toContainText("node-1");
    const rowMeta = (await row.locator("[data-row-meta]").textContent()) ?? "";
    const rowAddress =
      (await row.locator('[data-server-address] button [translate="no"]').textContent()) ?? "";
    const rowAdvisories = await row.locator("[data-advisories]").allTextContents();
    await page.getByRole("button", { name: "Cards" }).click();
    const card = page.locator(`[data-server-card="${SURVIVAL_ID}"]`);
    await expect(card.locator("[data-row-meta]")).toHaveText(rowMeta);
    await expect(card.locator("[data-card-address] button [translate=no]")).toHaveText(rowAddress);
    expect(await card.locator("[data-advisories]").allTextContents()).toEqual(rowAdvisories);
    // Survival is offline: its limits instead of two dashes, the reason for screen readers.
    await expect(card).toContainText("No live values while the server is not running.");
    await expect(card.locator("[data-usage=cpu] dd")).toHaveText("max. 200%");
    await expect(card.locator("[data-usage=memory] dd")).toHaveText("max. 4 GiB");
    await expect(card.locator("[data-usage=disk]")).toBeVisible();
    for (const usage of ["cpu", "memory", "disk"]) {
      await expect(
        page.locator(`[data-server-card="${LOBBY_ID}"] [data-usage=${usage}]`),
      ).toBeVisible();
    }
    await expect(card.getByRole("button", { name: /^More actions for Survival/ })).toBeVisible();
    await expect(card.getByRole("group", { name: /^Actions for Survival/ })).toBeVisible();
    // The whole card leads to the server: the name link's overlay takes a
    // click on the card body (`force` clicks there instead of refusing the
    // covered element).
    await card.locator("[data-usage=disk]").click({ force: true });
    await expect(page).toHaveURL(new RegExp(`/servers/${SURVIVAL_ID}`));
  });
});

// Alpenglow: the way back from a console keeps the filters and the place in the list.
test("going back from a console restores the filters and the scroll position", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 500 });
  await open(page, "/servers?mock=servers-many");
  await toolbar(page).getByRole("button", { name: "Mine", exact: true }).click();
  await expect(page).toHaveURL(/[?&]ownership=owner\b/);
  await expect(rows(page)).toHaveCount(12);
  const row = rows(page).nth(9);
  await row.scrollIntoViewIfNeeded();
  const top = await page.evaluate(() => window.scrollY);
  expect(top).toBeGreaterThan(100);
  await row.getByRole("link").first().click();
  await expect(page).toHaveURL(/\/servers\/srv_/);
  await expect(rows(page)).toHaveCount(0);
  await page.goBack();
  await expect(page).toHaveURL(/[?&]ownership=owner\b/);
  await expect(rows(page)).toHaveCount(12);
  await expect(toolbar(page).getByRole("button", { name: "Mine", exact: true })).toHaveAttribute(
    "aria-pressed",
    "true",
  );
  await expect
    .poll(async () => Math.abs((await page.evaluate(() => window.scrollY)) - top))
    .toBeLessThanOrEqual(2);
});

test.describe("German, long names, 320 px (TASK-0587 AC-02)", () => {
  test.use({ locale: "de-DE" });

  for (const layout of ["Tabelle", "Karten"] as const) {
    // Task: TASK-0587 AC-02
    test(`${layout}: long names and addresses reflow at 320 px`, async ({ page }) => {
      await page.setViewportSize({ width: 320, height: 900 });
      await open(page, "/servers?mock=servers-many");
      await page.getByRole("button", { name: layout }).click();
      await expect(page.getByRole("button", { name: layout })).toHaveAttribute(
        "aria-pressed",
        "true",
      );
      const items = layout === "Karten" ? cards(page) : rows(page);
      await expect(items).toHaveCount(12);
      await expect(page.getByRole("button", { name: "Mit mir geteilt" })).toBeVisible();
      await expectNoHorizontalScroll(page);
      // No item is wider than the page, also the longest German name.
      const widest = await items.evaluateAll((elements) =>
        Math.max(...elements.map((element) => element.scrollWidth - element.clientWidth)),
      );
      expect(widest).toBeLessThanOrEqual(0);
      const long = items.filter({ hasText: "Valheim-Wikinger-Gemeinschaftsserver-Nordlicht" });
      await expect(long).toBeVisible();
      await waitForAnimations(page);
      await expectNoAxeViolations(page);
    });
  }
});

// A value near its limit has a warning sign. The sign must not move the value:
// it stands on the baseline of its limit and the bars of a row are level.
for (const view of ["table", "cards"] as const) {
  test(`a value near its limit keeps its line and its bar in place (${view})`, async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 1000 });
    await open(page, "/servers?mock=servers-many");
    if (view === "cards") await page.getByRole("button", { name: "Cards" }).click();
    const server = page
      .locator("[data-server-row], [data-server-card]")
      .filter({ hasText: "Kreativwelt" });
    await expect(server.locator("[data-usage=cpu]")).toContainText("near the limit");
    const usages = await server.evaluate((element) =>
      ["cpu", "memory", "disk"].map((metric) => {
        const usage = element.querySelector(`[data-usage=${metric}]`) as Element;
        // The bottom edge of an empty inline block is the baseline of its text.
        const baselines = [...usage.querySelectorAll("span")]
          .filter((span) => /^[ /]*[0-9]/u.test(span.lastChild?.nodeValue ?? ""))
          .map((span) => {
            const probe = document.createElement("span");
            probe.className = "inline-block size-0";
            span.append(probe);
            const { bottom } = probe.getBoundingClientRect();
            probe.remove();
            return bottom;
          });
        return { baselines, bar: usage.querySelector("[data-meter]")?.getBoundingClientRect().top };
      }),
    );
    for (const { baselines } of usages) {
      expect(baselines.length).toBeGreaterThanOrEqual(2);
      expect(Math.max(...baselines) - Math.min(...baselines)).toBeLessThan(0.5);
    }
    expect(usages[0]?.bar).toBeDefined();
    expect(usages[0]?.bar).toBeCloseTo(usages[1]?.bar ?? 0, 1);
  });
}
