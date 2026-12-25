// TASK-0438: activity names its actors (never a raw ID) and lists times
// without seconds; the files toolbar has one primary menu, a "New" menu, an
// icon refresh and a folder filter, all with the keyboard; the sticky bulk bar
// never covers the focused row (WCAG 2.4.11); the preferences selects share
// the combobox trigger. axe in both colour schemes at 1440 and 390 px, and
// screenshots for the task's Results.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { recordCspViolations, unexpectedCspViolations } from "./helpers";

const LOBBY = "srv_01jd0000000000000000000001";
const FILES = `/servers/${LOBBY}/files?path=.&mock=servers`;
const RAW_ID = /\b(sub|usr|key|node)_[0-7][0-9a-z]{25}\b/u;
const SECONDS = /\d:\d{2}:\d{2}/u;

async function openFiles(page: Page, url = FILES) {
  await page.goto(url);
  await expect(page.getByRole("table")).toBeVisible();
}

test.describe("activity: names and times", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  // Task: TASK-0438 AC-01
  // Task: TASK-0438 AC-02
  test("server activity, audit log and nodes rail: names and list times; servers rail: no IDs", async ({
    page,
  }) => {
    const violations = await recordCspViolations(page);
    await page.goto(`/servers/${LOBBY}/activity?mock=servers`);
    const list = page.getByRole("list", { name: "Activity of Lobby" });
    await expect(list).toBeVisible();
    // The mock's subuser is named by its e-mail (the subuser list is readable).
    await expect(list.getByRole("article").first()).toContainText(
      "moderatorin.fuer.die.weltenbummler-community@beispiel-hosting.example",
    );
    await expect(list).not.toContainText(RAW_ID);
    await expect(list).not.toContainText(SECONDS);
    const time = list.locator("time").first();
    await expect(time).toHaveAttribute("title", SECONDS);

    await page.goto("/admin/activity?mock=servers");
    const audit = page.getByRole("list", { name: "Audit log" });
    await expect(audit).toBeVisible();
    await expect(audit).not.toContainText(RAW_ID);
    await expect(audit).not.toContainText(SECONDS);

    await page.goto("/servers?mock=servers");
    const rail = page.locator('[data-rail="activity"]');
    await expect(rail.locator("[data-activity-event]").first()).toBeVisible();
    await expect(rail).not.toContainText(RAW_ID);
    // List times without seconds, the full stamp in the title (TASK-0432 follow-up).
    await expect(rail).not.toContainText(SECONDS);
    await expect(rail.locator("time").first()).toHaveAttribute("title", SECONDS);
    // An SFTP write by a subuser without a readable name gets a word, not its ID.
    const sftp = rail.locator('[data-activity-event="server:sftp.write"]').first();
    await expect(sftp).toContainText(/^(Unknown subuser|SFTP access) /u);

    // The nodes rail: names and list times, the full stamp in the title.
    await page.goto("/admin/nodes?mock=servers");
    const nodes = page.getByRole("list", { name: "Recent node activity" });
    await expect(nodes).toBeVisible();
    await expect(nodes).not.toContainText(RAW_ID);
    await expect(nodes).not.toContainText(SECONDS);
    await expect(nodes.locator("time").first()).toHaveAttribute("title", SECONDS);
    expect(unexpectedCspViolations(await violations())).toEqual([]);
  });
});

test.describe("files toolbar", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  // Task: TASK-0438 AC-03
  test("keyboard: refresh, New and Upload menus, filter in this folder", async ({ page }) => {
    const violations = await recordCspViolations(page);
    await openFiles(page);
    const actions = page.getByRole("group", { name: "Folder actions" });
    const refresh = actions.getByRole("button", { name: "Refresh the folder" });
    await refresh.focus();
    await page.keyboard.press("Enter");
    await expect(refresh).toBeFocused();

    // New: Tab to it, open with Enter, arrows move, Escape returns.
    await page.keyboard.press("Tab");
    const create = actions.getByRole("button", { name: "New" });
    await expect(create).toBeFocused();
    await page.keyboard.press("Enter");
    const menu = page.getByRole("menu");
    await expect(menu.getByRole("menuitem")).toHaveText(["Folder", "File"]);
    await page.keyboard.press("Escape");
    await expect(create).toBeFocused();
    // The closing animation keeps the menu in the DOM for a moment.
    await expect(page.getByRole("menu")).toHaveCount(0);

    // Upload is the one primary action: Files, Folder (and "From a URL" on
    // nodes with the parity remainder, which this mock server lacks).
    await page.keyboard.press("Tab");
    const upload = actions.getByRole("button", { name: "Upload" });
    await expect(upload).toBeFocused();
    await page.keyboard.press("ArrowDown");
    await expect(page.getByRole("menu").getByRole("menuitem")).toHaveText(["Files", "Folder"]);
    await page.keyboard.press("Escape");
    await expect(upload).toBeFocused();
    await expect(page.getByRole("menu")).toHaveCount(0);

    // New → Folder opens the dialog; Escape brings the focus back to "New".
    await create.click();
    await page.getByRole("menuitem", { name: "Folder" }).click();
    const dialog = page.getByRole("dialog");
    await expect(dialog.getByLabel("Folder name")).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(create).toBeFocused();

    // Filter in this folder: Enter applies it into the URL.
    const filter = page.getByLabel("Filter in this folder");
    await filter.fill("conf");
    await filter.press("Enter");
    await expect(page).toHaveURL(/filter=conf/u);
    await expect(
      page.getByRole("status").filter({ hasText: /^Showing \d+ of \d+ entries$/u }),
    ).toBeVisible();
    await page.getByRole("button", { name: "Reset filters" }).first().click();
    await expect(page).not.toHaveURL(/filter=/u);
    expect(unexpectedCspViolations(await violations())).toEqual([]);
  });

  // Task: TASK-0438 AC-03
  test("the breadcrumb shows at the top folder; links and modified times stay on one line", async ({
    page,
  }) => {
    await openFiles(page);
    const crumbs = page.getByRole("navigation", { name: "Folder path" });
    await expect(crumbs.getByText("Server files")).toHaveAttribute("aria-current", "page");
    const link = page.getByRole("row").filter({ hasText: "Link (not followed)" }).first();
    await expect(link).toBeVisible();
    // The size cell of a link holds no wrapped note: the row stays one line high.
    const height = await link.evaluate((element) => element.getBoundingClientRect().height);
    expect(height).toBeLessThanOrEqual(44);
    const table = page.getByRole("table");
    await expect(table).not.toContainText(SECONDS);
    await expect(table.locator("time").first()).toHaveAttribute("title", SECONDS);
  });
});

/** Where the focused control sits relative to the bulk bar (viewport px). */
async function focusAgainstBar(page: Page) {
  return page.evaluate(() => {
    const active = document.activeElement as HTMLElement | null;
    const bar = document.querySelector("[data-bulk-bar]");
    if (active === null || bar === null) return { covered: true, active: [], bar: [] };
    const a = active.getBoundingClientRect();
    const b = bar.getBoundingClientRect();
    return {
      covered: a.bottom > b.top && a.top < b.bottom,
      inView: a.top >= 0 && a.bottom <= window.innerHeight,
      active: [a.top, a.bottom],
      bar: [b.top, b.bottom],
    };
  });
}

/** Two frames: the bar's measured scroll margin is committed and applied. */
async function settle(page: Page) {
  await page.evaluate(
    () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))),
  );
}

test.describe("bulk bar over a focused checkbox (WCAG 2.4.11, review B1)", () => {
  for (const height of [600, 700, 844, 900] as const) {
    // Task: TASK-0438 AC-03
    test(`390 x ${height}: Space on a checkbox near the bottom keeps it visible`, async ({
      page,
    }) => {
      await page.setViewportSize({ width: 390, height });
      await openFiles(page);
      const boxes = page.getByRole("checkbox", { name: /^Select (?!all)/u });
      const last = boxes.last();
      await last.waitFor();
      // Place the checkbox just above the bottom edge, as scrolling the list does.
      await last.evaluate((element) => {
        const rect = element.getBoundingClientRect();
        window.scrollBy(0, rect.bottom - (window.innerHeight - 40));
        (element as HTMLElement).focus({ preventScroll: true });
      });
      await page.keyboard.press("Space");
      await expect(last).toBeChecked();
      await expect(page.locator("[data-bulk-bar]")).toBeVisible();
      await settle(page);
      // Immediately, before any Tab: the focus is not under the bar.
      let state = await focusAgainstBar(page);
      expect(state, JSON.stringify(state)).toMatchObject({ covered: false, inView: true });
      await expect(last).toBeFocused();

      // A wrapped bar (more actions: two selected) and a narrower, shorter window.
      await boxes.nth(-2).check();
      await last.focus();
      await page.setViewportSize({ width: 320, height: height - 100 });
      await settle(page);
      await expect(page.locator("[data-bulk-bar]")).toBeVisible();
      const barHeight = await page
        .locator("[data-bulk-bar]")
        .evaluate((element) => element.getBoundingClientRect().height);
      expect(barHeight).toBeGreaterThan(60); // wraps on a phone
      state = await focusAgainstBar(page);
      expect(state, JSON.stringify(state)).toMatchObject({ covered: false, inView: true });
      await expect(last).toBeFocused();
    });
  }
});

for (const width of [1440, 390] as const) {
  test.describe(`${width} px`, () => {
    test.use({ viewport: { width, height: width === 390 ? 844 : 900 } });

    // Task: TASK-0438 AC-03 (WCAG 2.4.11 and 2.5.8)
    test("the bulk bar never covers the focused row; checkboxes have a 24 px target", async ({
      page,
    }) => {
      await openFiles(page);
      const boxes = page.getByRole("checkbox", { name: /^Select (?!all)/u });
      const target = await boxes
        .first()
        .evaluate((box) => box.closest("label")?.getBoundingClientRect().height ?? 0);
      expect(target).toBeGreaterThanOrEqual(24);
      await boxes.first().check();
      const bar = page.locator("[data-bulk-bar]");
      await expect(bar).toBeVisible();
      // Walk the rows with Tab: no focused control sits under the bar or the sticky head.
      await boxes.first().focus();
      for (let step = 0; step < 24; step += 1) {
        await page.keyboard.press("Tab");
        const covered = await page.evaluate(() => {
          const active = document.activeElement;
          const barElement = document.querySelector("[data-bulk-bar]");
          if (active === null || barElement === null || barElement.contains(active)) return false;
          if (active.closest("tbody") === null) return false;
          const rect = active.getBoundingClientRect();
          const barRect = barElement.getBoundingClientRect();
          const head = document.querySelector("thead th")?.getBoundingClientRect();
          const underBar = rect.bottom > barRect.top && rect.top < barRect.bottom;
          const underHead = head !== undefined && head.bottom > 0 && rect.top < head.bottom - 1;
          return underBar || underHead;
        });
        expect(covered).toBe(false);
      }
    });

    for (const colorScheme of ["dark", "light"] as const) {
      test(`axe and screenshots (${colorScheme})`, async ({ page }, testInfo) => {
        await page.emulateMedia({ colorScheme });
        await openFiles(page);
        await expectNoAxeViolations(page);
        await expectNoHorizontalScroll(page);
        await page.screenshot({ path: testInfo.outputPath(`files-${width}-${colorScheme}.png`) });
        // With a selection (the sticky bulk bar) and with a filter.
        await page
          .getByRole("checkbox", { name: /^Select (?!all)/u })
          .first()
          .check();
        await waitForAnimations(page);
        await expectNoAxeViolations(page);
        await openFiles(page, `${FILES}&filter=s`);
        await expectNoAxeViolations(page);
        await page.screenshot({
          path: testInfo.outputPath(`files-filter-${width}-${colorScheme}.png`),
        });
        // The upload menu open.
        await page.getByRole("button", { name: "Upload" }).click();
        await expect(page.getByRole("menu")).toBeVisible();
        await waitForAnimations(page);
        await page.screenshot({
          path: testInfo.outputPath(`files-menu-${width}-${colorScheme}.png`),
        });
        await page.keyboard.press("Escape");

        await page.goto(`/servers/${LOBBY}/activity?mock=servers`);
        await expect(page.getByRole("list", { name: "Activity of Lobby" })).toBeVisible();
        await expectNoAxeViolations(page);
        await expectNoHorizontalScroll(page);
        await page.screenshot({
          path: testInfo.outputPath(`server-activity-${width}-${colorScheme}.png`),
        });

        await page.goto("/servers?mock=servers");
        await expect(
          page.locator('[data-rail="activity"] [data-activity-event]').first(),
        ).toBeVisible();
        await page.screenshot({
          path: testInfo.outputPath(`servers-rail-${width}-${colorScheme}.png`),
        });

        await page.goto("/account/preferences?mock=servers");
        await expect(page.getByLabel("Units for memory and disk sizes")).toBeVisible();
        await expectNoAxeViolations(page);
        await expectNoHorizontalScroll(page);
        await page.screenshot({
          path: testInfo.outputPath(`preferences-${width}-${colorScheme}.png`),
        });
      });
    }
  });
}

test.describe("preferences selects", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  // Task: TASK-0438 AC-04
  test("units select and time zone combobox share height, edge and chevron", async ({ page }) => {
    await page.goto("/account/preferences?mock=servers");
    const units = page.getByLabel("Units for memory and disk sizes");
    await expect(units).toBeVisible();
    const zone = page.getByRole("combobox", { name: /time zone/iu }).first();
    const select = await units.evaluate((element) => {
      const style = getComputedStyle(element);
      return {
        height: element.getBoundingClientRect().height,
        border: style.borderTopWidth,
        appearance: style.appearance,
      };
    });
    const group = await zone.evaluate((element) => {
      const box = element.parentElement as HTMLElement;
      return {
        height: box.getBoundingClientRect().height,
        border: getComputedStyle(box).borderTopWidth,
      };
    });
    expect(select.height).toBe(group.height);
    expect(select.border).toBe(group.border);
    expect(select.appearance).toBe("none");
    // The same 16 px chevron, 12 px from the right edge.
    const chevrons = await page.evaluate(() =>
      [...document.querySelectorAll("svg.lucide-chevron-down")]
        .map((icon) => icon.getBoundingClientRect())
        .filter((rect) => rect.width > 0)
        .map((rect) => Math.round(rect.width)),
    );
    expect(chevrons.length).toBeGreaterThanOrEqual(2);
    expect(new Set(chevrons)).toEqual(new Set([16]));
  });
});
