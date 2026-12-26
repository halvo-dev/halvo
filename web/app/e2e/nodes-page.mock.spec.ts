// TASK-0280: the node cards and the add-node dialog in the mock build — axe in
// both colour schemes with 1, 3 and 12 nodes and with the dialog open, reflow
// at 320 CSS px, and adding a node with the keyboard only (focus into the
// dialog, onto its title once the commands show, back to the button on Esc).
import { expect, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";

const ADD = /^(Add a node|Knoten hinzufügen)$/;

for (const colorScheme of ["dark", "light"] as const) {
  for (const count of [1, 3, 12]) {
    test(`axe: ${count} node(s) (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await page.goto(`/admin/nodes?mock=nodes-${count}`);
      await expect(page.locator("article[data-node]")).toHaveCount(count);
      await expect(page.locator("[data-sparkline=loading]")).toHaveCount(0);
      await expectNoAxeViolations(page);
    });
  }

  test(`axe: the add dialog (${colorScheme})`, async ({ page }) => {
    await page.emulateMedia({ colorScheme });
    await page.goto("/admin/nodes?mock=nodes-3");
    await page.getByRole("button", { name: ADD }).click();
    await expect(page.getByRole("dialog")).toBeVisible();
    await waitForAnimations(page);
    await expectNoAxeViolations(page);
  });
}

test("shows offline hints, the 501 case and one list with 12 nodes", async ({ page }) => {
  await page.goto("/admin/nodes?mock=nodes-12");
  await expect(page.locator("[data-node-cards] article")).toHaveCount(12);
  await expect(page.locator("[data-attention=offline]")).toHaveCount(2);
  await expect(page.locator("[data-attention=offline]").first()).toContainText(
    "systemctl status halvod",
  );
  await expect(page.locator("[data-sparkline=unavailable]")).toHaveCount(1);
  await expect(page.locator("[data-badge=maintenance]")).toHaveCount(1);
  await expect(page.locator("[data-node-summary] [data-count=online]")).toContainText("9");
});

test("hides the tag filter without tags and reflows at 320 px", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 800 });
  await page.goto("/admin/nodes?mock=nodes-1");
  await expect(page.locator("article[data-node]")).toHaveCount(1);
  await expect(page.locator("search")).toHaveCount(0);
  await expectNoHorizontalScroll(page);
  await page.goto("/admin/nodes?mock=nodes-12");
  await expect(page.locator("article[data-node]")).toHaveCount(12);
  await expect(page.locator("search")).toHaveCount(1);
  await expectNoHorizontalScroll(page);
});

test("adds a node with the keyboard and returns the focus", async ({ page }) => {
  await page.goto("/admin/nodes?mock=nodes-1");
  const add = page.getByRole("button", { name: ADD });
  await add.focus();
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByLabel(/^(Name)$/)).toBeFocused();
  await page.keyboard.type("fra-05");
  await page.keyboard.press("Tab");
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.type("https://fra-05.example.com:8443");
  await page.keyboard.press("Enter");
  await expect(dialog.getByTestId("install-command")).toBeVisible();
  await expect(dialog.getByRole("heading", { name: /fra-05/ })).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(add).toBeFocused();
  await expect(page.locator("article[data-node]")).toHaveCount(2);
});

// TASK-0640: at rest the share stands in the value line only; a percentage at the
// start of the chart read like the value of an hour ago.
for (const width of [1440, 390]) {
  test(`the usage charts show a value only under the cursor (${width} px)`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await page.goto("/admin/nodes/node_01jd0000000000000000000001?mock=servers");
    const cpu = page.locator('[data-node-usage] [data-usage="cpu"]');
    const readout = cpu.locator("[data-history-readout]");
    await expect(cpu.locator("dd").first()).toHaveText(/^1[.,]4 .+ 8 .+ · 1[78]\s?%$/);
    // Screen readers still get it: clipped, not removed.
    const shown = async () => ((await readout.boundingBox())?.width ?? 0) > 1;
    await expect.poll(shown).toBe(false);
    const before = await cpu.boundingBox();
    await cpu.locator("svg[tabindex], [tabindex='0']").first().focus();
    await page.keyboard.press("ArrowLeft");
    await expect.poll(shown).toBe(true);
    await expect(readout).toContainText("%");
    expect(await cpu.boundingBox()).toEqual(before);
    await expectNoHorizontalScroll(page);
  });
}

// TASK-0640: unknown is not zero, so it gets no empty bar.
test("draws no meter for a node without CPU data", async ({ page }) => {
  await page.goto("/admin/nodes?mock=nodes-12");
  const card = page.getByRole("article", { name: "hel-02" });
  await expect(card.locator("[data-sparkline=unavailable]")).toBeVisible();
  await expect(card.locator('[data-usage="cpu"] [data-meter]')).toHaveCount(0);
  await expect(card.locator('[data-usage="memory"] [data-meter]')).toBeVisible();
});
