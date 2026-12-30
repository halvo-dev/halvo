// TASK-0311 (coordinator-approved 2026-12-01, found in TASK-0309): a Callout
// places its actions by its own width (container query), not the viewport's.
// In a narrow column or on a phone the actions wrap below the text, so a long
// action label never squeezes the text column. Checked on the node
// reachability callout in the technical details of the node page, at 1280
// and 320 px, in German-length English and in the en-XA pseudo locale.
import { expect, type Locator, type Page, test } from "@playwright/test";
import { expectNoHorizontalScroll } from "./axe";
import { allowNodeAddress } from "./helpers";

const NODE = "/admin/nodes/node_01jd0000000000000000000001";

async function openCallout(page: Page): Promise<Locator> {
  await allowNodeAddress(page, "https://node-1.example.com:8443");
  await page.goto(`${NODE}?mock=parity`);
  await page.locator("[data-node-details] summary").click();
  await page.locator("[data-node-reachability-check]").click();
  const callout = page.locator("[data-node-reachability=unreachable] [data-slot=callout]").first();
  await expect(callout).toBeVisible();
  return callout;
}

/** The text column keeps room, and the actions sit beside or below the text, never over it. */
async function expectReadable(callout: Locator, minTextWidth: number): Promise<void> {
  const title = await callout.locator("[data-slot=callout-title]").boundingBox();
  const actions = await callout.locator("[data-slot=callout-actions]").boundingBox();
  const box = await callout.boundingBox();
  expect(title).not.toBeNull();
  expect(actions).not.toBeNull();
  expect(box).not.toBeNull();
  if (title === null || actions === null || box === null) return;
  expect(title.width).toBeGreaterThanOrEqual(minTextWidth);
  const beside = actions.x >= title.x + title.width - 1;
  const below = actions.y >= title.y + title.height - 1;
  expect(beside || below).toBe(true);
  // Nothing spills out of the callout.
  expect(actions.x + actions.width).toBeLessThanOrEqual(box.x + box.width + 1);
}

for (const locale of ["en-US", "en-XA"] as const) {
  test.describe(`callout layout (${locale})`, () => {
    test.use({ locale });

    // Task: TASK-0311 AC-05
    test("a narrow column keeps the text readable", async ({ page }) => {
      await page.setViewportSize({ width: 1280, height: 800 });
      const callout = await openCallout(page);
      // Before the fix the text column shrank to ~30 px.
      await expectReadable(callout, 160);
    });

    // Task: TASK-0311 AC-05
    test("at 320 px the actions wrap below the text", async ({ page }) => {
      await page.setViewportSize({ width: 320, height: 720 });
      const callout = await openCallout(page);
      await expectReadable(callout, 150);
      const title = await callout.locator("[data-slot=callout-title]").boundingBox();
      const actions = await callout.locator("[data-slot=callout-actions]").boundingBox();
      if (title !== null && actions !== null) {
        expect(actions.y).toBeGreaterThanOrEqual(title.y + title.height - 1);
      }
      await expectNoHorizontalScroll(page);
    });
  });
}
