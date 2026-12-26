// Alpenglow: layout rules that several areas share. Settings rows follow the
// width of their own panel, a tabbed page keeps its action in the title row,
// and the dashboard's status column has room for its pill.
import { expect, type Locator, test } from "@playwright/test";
import { expectNoHorizontalScroll } from "./axe";

async function boxOf(locator: Locator) {
  const box = await locator.boundingBox();
  if (box === null) throw new Error("not rendered");
  return box;
}

test.describe("settings rows", () => {
  const PAGES = [
    { path: "/admin/settings/mail", setting: "mail.host", width: 1440, stacked: true },
    { path: "/admin/settings", setting: "app.name", width: 1440, stacked: false },
    { path: "/admin/settings", setting: "app.name", width: 390, stacked: true },
  ] as const;
  for (const { path, setting, width, stacked } of PAGES) {
    test(`${path} at ${width} px: ${stacked ? "label above" : "label beside"} the control`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height: 900 });
      await page.goto(`${path}?mock=servers`);
      const row = page.locator(`[data-setting="${setting}"]`);
      const label = await boxOf(row.locator("> :nth-child(1)"));
      const control = await boxOf(row.locator("> :nth-child(2)"));
      if (stacked) {
        expect(control.y).toBeGreaterThanOrEqual(label.y + label.height);
        expect(control.x).toBe(label.x);
      } else {
        expect(control.x).toBeGreaterThanOrEqual(label.x + label.width);
        expect(control.y).toBe(label.y);
        expect(label.width).toBeGreaterThan(260);
      }
    });
  }
});

test.describe("switch rows", () => {
  for (const width of [320, 390, 1024, 1440]) {
    test(`notification mails at ${width} px: the switch beside its label, at the right edge`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height: 900 });
      await page.goto("/admin/settings/mail?mock=servers");
      const rows = page.locator('[data-setting^="mail.notify."]');
      await expect(rows.first()).toBeVisible();
      for (const row of await rows.all()) {
        const frame = await boxOf(row);
        const label = await boxOf(row.locator("label"));
        const toggle = await boxOf(row.getByRole("switch"));
        const middle = toggle.y + toggle.height / 2;
        expect(middle).toBeGreaterThan(label.y);
        expect(toggle.x).toBeGreaterThanOrEqual(label.x + label.width);
        expect(frame.x + frame.width - (toggle.x + toggle.width)).toBeLessThan(26);
      }
    });
  }
});

test.describe("the action of a tabbed page", () => {
  for (const { path, nav, action } of [
    { path: "/admin/backups/targets", nav: "Backup sections", action: "Add a target" },
    { path: "/admin/database-hosts", nav: "Database sections", action: "Add host" },
  ]) {
    for (const width of [1440, 390]) {
      test(`${path} at ${width} px: beside the title, above the tabs`, async ({ page }) => {
        await page.setViewportSize({ width, height: 844 });
        await page.goto(`${path}?mock=servers`);
        const title = await boxOf(page.getByRole("heading", { level: 1 }));
        const button = await boxOf(page.getByRole("main").getByRole("button", { name: action }));
        const tabs = await boxOf(page.getByRole("navigation", { name: nav }));
        const middle = button.y + button.height / 2;
        expect(middle).toBeGreaterThan(title.y);
        expect(middle).toBeLessThan(title.y + title.height);
        expect(button.x).toBeGreaterThan(title.x + title.width);
        expect(button.y + button.height).toBeLessThanOrEqual(tabs.y);
      });
    }
  }
});

test.describe("the dashboard's server table, German", () => {
  test.use({ locale: "de-DE" });

  test("an unknown state stays inside its column", async ({ page }) => {
    await page.goto("/admin?mock=node-outage");
    const pill = page
      .locator("[data-server-row] [data-slot=state-label]", { hasText: "Status unbekannt" })
      .first();
    for (const width of [320, 375, 390, 560, 768, 1081, 1440]) {
      await page.setViewportSize({ width, height: 900 });
      await expect(pill).toBeVisible();
      const fit = await pill.evaluate((element) => {
        const cell = element.closest("td")?.getBoundingClientRect();
        const text = document.createRange();
        text.selectNodeContents(element);
        const box = element.getBoundingClientRect();
        return {
          inPill: text.getBoundingClientRect().right <= box.right,
          inCell: box.right <= (cell?.right ?? 0),
          oneLine: box.height < 32,
        };
      });
      expect(fit, `${width} px`).toEqual({ inPill: true, inCell: true, oneLine: true });
      await expectNoHorizontalScroll(page);
    }
  });
});
