// TASK-0330 AC-02, AC-04: a node in measured disk quota mode shows the compact
// warning on its page and on its card in the list. axe in both colour schemes
// with the disclosure closed and open, the disclosure with the keyboard only,
// and reflow at 320 CSS px with the German texts (Sie).
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";

const NODE = "/admin/nodes/node_01jd0000000000000000000001";

function warning(page: Page) {
  return page.locator("[data-warning=disk-quota-mode]");
}

const states: { name: string; open: (page: Page) => Promise<void> }[] = [
  {
    name: "node page, disclosure closed",
    open: async (page) => {
      await page.goto(`${NODE}?mock=node-measured`);
      await expect(warning(page)).toContainText("Disk limits are only measured, not enforced");
    },
  },
  {
    name: "node page, disclosure open",
    open: async (page) => {
      await page.goto(`${NODE}?mock=node-measured`);
      await warning(page).getByText("Why and how to fix this").click();
      await expect(warning(page).getByRole("link", { name: /Getting hard quotas/ })).toBeVisible();
    },
  },
  {
    name: "node list card",
    open: async (page) => {
      await page.goto("/admin/nodes?mock=node-measured");
      await expect(
        page.getByRole("article", { name: "node-1" }).locator("[data-warning=disk-quota-mode]"),
      ).toBeVisible();
    },
  },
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

test("opens and closes the why and the fix with the keyboard", async ({ page }) => {
  await page.goto(`${NODE}?mock=node-measured`);
  const callout = warning(page);
  const summary = callout.locator("summary");
  const link = callout.getByRole("link", { name: /Getting hard quotas/ });
  await expect(link).toBeHidden();
  await summary.focus();
  await expect(summary).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(link).toBeVisible();
  await expect(callout).toContainText("longer than 30 seconds");
  await page.keyboard.press("Tab");
  await expect(link).toBeFocused();
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Space");
  await expect(link).toBeHidden();
});

test("a node with hard quotas shows no warning", async ({ page }) => {
  await page.goto(`${NODE}?mock=servers`);
  await page.locator("[data-node-details] summary").click();
  await expect(page.getByRole("region", { name: "Host" })).toContainText("Hard disk quotas active");
  await expect(warning(page)).toHaveCount(0);
});

test.describe("reflow at 320 CSS px with the German texts", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  test("node page with the open disclosure", async ({ page }) => {
    await page.goto(`${NODE}?mock=node-measured`);
    const callout = warning(page);
    await expect(callout).toContainText("Speicherlimits nur gemessen, nicht hart durchgesetzt");
    await callout.getByText("Ursache und Abhilfe").click();
    await expect(callout).toContainText("legen Sie das Serververzeichnis");
    await expectNoHorizontalScroll(page);
  });

  test("node list card", async ({ page }) => {
    await page.goto("/admin/nodes?mock=node-measured");
    await expect(warning(page)).toContainText("Speicherlimits nur gemessen");
    await expectNoHorizontalScroll(page);
  });
});
