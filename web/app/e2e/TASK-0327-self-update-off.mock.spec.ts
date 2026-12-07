// TASK-0327: a node whose daemon runs with HALVOD_SELF_UPDATE=disabled
// (mock scenario `updates-node-off`: node-1 refused its last run with
// feature_unavailable, and refuses every new one). The Updates page, the node
// page and the node list show the compact state with the manual-update link;
// the node's update box is disabled with that reason. axe in both colour
// schemes, the keyboard flow "offer again → update → refused again", German
// (Sie) at 320 CSS px and the en-XA pseudo locale without truncation or
// horizontal scroll. Screenshots go to TASK0327_SHOTS when it is set.
import { join } from "node:path";
import { expect, type Page, test } from "@playwright/test";
import { pseudoPattern } from "../src/mocks/pseudo-text";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { MOCK_PASSWORD } from "./helpers";
import { expectNoTruncation } from "./layout";

const NODE_ID = "node_01jd0000000000000000000001";
const UPDATES = "/admin/updates?mock=updates-node-off";
const NODE_PAGE = `/admin/nodes/${NODE_ID}?mock=updates-node-off`;
const NODES = "/admin/nodes?mock=updates-node-off";

async function shot(page: Page, name: string) {
  const dir = process.env.TASK0327_SHOTS;
  if (dir === undefined) return;
  await waitForAnimations(page);
  await page.screenshot({ path: join(dir, `${name}.png`), fullPage: false });
}

function nodeRow(page: Page) {
  return page.locator(`[data-node-update="${NODE_ID}"]`);
}

/** The mock panel answers sudo_required outside sudo mode; the sudo dialog asks once. */
async function confirmSudo(page: Page) {
  const dialog = page.getByRole("dialog", { name: "Confirm it is you" });
  await expect(dialog).toBeVisible();
  await dialog
    .getByLabel("Password", { exact: true })
    .and(page.locator("input[type=password]"))
    .focus();
  await page.keyboard.type(MOCK_PASSWORD);
  await page.keyboard.press("Enter");
  await expect(dialog).toBeHidden();
}

for (const scheme of ["dark", "light"] as const) {
  // Task: TASK-0327 AC-01, AC-02, AC-03
  test(`the state on the Updates page, node page and node list passes axe in ${scheme}`, async ({
    page,
  }) => {
    await page.emulateMedia({ colorScheme: scheme });
    await page.setViewportSize({ width: 1280, height: 800 });

    await page.goto(UPDATES);
    const row = nodeRow(page);
    await expect(row.locator('[data-self-update="off"]')).toHaveText("Self-update off");
    const box = page.getByRole("checkbox", { name: "node-1" });
    await expect(box).toBeDisabled();
    await expect(box).toHaveAccessibleDescription(
      "Self-update turned off on this node. Update its packages on the node itself.",
    );
    await expect(row.getByRole("link", { name: /How to update a node by hand/ })).toBeVisible();
    await expect(page.getByText("This is not available yet.")).toHaveCount(0);
    await expectNoAxeViolations(page);
    await row.evaluate((element) => element.scrollIntoView({ block: "center" }));
    await shot(page, `updates-row-${scheme}`);

    await page.goto(NODE_PAGE);
    const callout = page.locator('[data-slot="callout"][data-self-update="off"]');
    await expect(callout).toBeVisible();
    await expect(callout).toContainText("Self-update turned off on this node");
    await expectNoAxeViolations(page);
    await shot(page, `node-page-${scheme}`);

    await page.goto(NODES);
    await expect(page.getByText("Self-update turned off on this node.")).toBeVisible();
    await expect(page.locator('[data-self-update="off"]')).toHaveCount(1);
    await expectNoAxeViolations(page);
    await shot(page, `node-list-${scheme}`);
  });
}

// Task: TASK-0327 AC-01, AC-03
test("keyboard: offer the update again, start it, and the refusal shows the state again", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto(UPDATES);
  const row = nodeRow(page);
  const offer = row.getByRole("button", { name: "Offer the update again" });
  await offer.focus();
  await page.keyboard.press("Enter");
  const box = page.getByRole("checkbox", { name: "node-1" });
  await expect(box).toBeEnabled();
  await expect(box).toBeFocused();
  await page.keyboard.press("Space");
  await expect(box).toBeChecked();

  const start = page.getByRole("button", { name: "Update the chosen nodes to 1.1.0" });
  await start.focus();
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("alertdialog", { name: "Update 1 node to 1.1.0?" });
  await expect(dialog).toBeVisible();
  await dialog.getByRole("button", { name: "Update the nodes" }).focus();
  await page.keyboard.press("Enter");
  await confirmSudo(page);
  await expect(page.getByText("The update of 1 node was started.")).toBeVisible();
  // The daemon refuses the new run: the row shows the state again, the box is disabled.
  await expect(row.locator('[data-self-update="off"]')).toHaveText("Self-update off", {
    timeout: 15_000,
  });
  await expect(box).toBeDisabled();
  await expectNoAxeViolations(page);
});

test.describe("German (Sie) at 320 CSS px", () => {
  test.use({ locale: "de-DE", viewport: { width: 320, height: 640 } });

  // Task: TASK-0327 AC-02
  test("the row and the node notice reflow without horizontal scroll", async ({ page }) => {
    await page.goto(UPDATES);
    const row = nodeRow(page);
    await expect(
      row.getByText(
        "Selbst-Update auf diesem Knoten ausgeschaltet. Aktualisieren Sie die Pakete direkt auf dem Knoten.",
      ),
    ).toBeVisible();
    await expect(row.getByRole("button", { name: "Update wieder anbieten" })).toBeVisible();
    await row.scrollIntoViewIfNeeded();
    await expectNoHorizontalScroll(page);
    await shot(page, "updates-row-de-320");

    await page.goto(NODE_PAGE);
    await expect(page.getByText("Selbst-Update auf diesem Knoten ausgeschaltet")).toBeVisible();
    await expectNoHorizontalScroll(page);
    await shot(page, "node-page-de-320");
  });
});

for (const width of [1280, 320] as const) {
  test.describe(`pseudo-locale en-XA at ${width} px`, () => {
    test.use({ locale: "en-XA", viewport: { width, height: 800 } });

    // Task: TASK-0327 AC-02
    test("longer texts are not cut", async ({ page }) => {
      await page.goto(UPDATES);
      await expect(nodeRow(page).getByText(pseudoPattern("Self-update off"))).toBeVisible();
      await expectNoHorizontalScroll(page);
      await expectNoTruncation(page);

      await page.goto(NODE_PAGE);
      await expect(
        page.getByText(pseudoPattern("Self-update turned off on this node")),
      ).toBeVisible();
      await expectNoHorizontalScroll(page);
      await expectNoTruncation(page);

      await page.goto(NODES);
      await expect(
        page.getByText(pseudoPattern("Self-update turned off on this node.")),
      ).toBeVisible();
      await expectNoHorizontalScroll(page);
      await expectNoTruncation(page);
    });
  });
}
