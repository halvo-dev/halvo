// TASK-0685: a node whose daemon runs as a Docker image (mock scenario
// `updates-node-image`: node-1). Its page shows the Compose commands with copy
// buttons, the Updates page offers no update for it and links the commands.
// axe in both colour schemes with the commands open, the keyboard, German (Sie)
// at 320 CSS px and the en-XA pseudo locale without truncation or horizontal
// scroll. Screenshots go to TASK0685_SHOTS when it is set.
import { join } from "node:path";
import { expect, type Page, test } from "@playwright/test";
import { pseudoPattern } from "../src/mocks/pseudo-text";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { expectNoTruncation } from "./layout";

const NODE_ID = "node_01jd0000000000000000000001";
const UPDATES = "/admin/updates?mock=updates-node-image";
const NODE_PAGE = `/admin/nodes/${NODE_ID}?mock=updates-node-image`;

async function shot(page: Page, name: string) {
  const dir = process.env.TASK0685_SHOTS;
  if (dir === undefined) return;
  await waitForAnimations(page);
  await page.screenshot({ path: join(dir, `${name}.png`), fullPage: false });
}

const callout = (page: Page) => page.locator('[data-slot="callout"][data-deployment="image"]');
const nodeRow = (page: Page) => page.locator(`[data-node-update="${NODE_ID}"]`);

for (const scheme of ["dark", "light"] as const) {
  // Task: TASK-0685 AC-02
  test(`the commands and the row pass axe in ${scheme}`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: scheme });
    await page.setViewportSize({ width: 1280, height: 800 });

    await page.goto(UPDATES);
    const row = nodeRow(page);
    await expect(row.locator('[data-deployment="image"]')).toHaveText("Docker image");
    await expect(row.getByRole("checkbox")).toHaveCount(0);
    await expectNoAxeViolations(page);
    await row.evaluate((element) => element.scrollIntoView({ block: "center" }));
    await shot(page, `updates-row-${scheme}`);

    // The keyboard: from the row to the node, and the commands open.
    await row.getByRole("link", { name: "Commands for node-1" }).focus();
    await page.keyboard.press("Enter");
    const notice = callout(page);
    await expect(notice).toContainText("This node runs as a Docker image");
    await notice.locator("summary").focus();
    await page.keyboard.press("Enter");
    await expect(notice.getByTestId("image-line")).toHaveText(
      /^HALVOD_IMAGE=ghcr\.io\/halvo-dev\/halvod:\d+\.\d+\.\d+@sha256:<digest>$/,
    );
    await expect(notice.getByRole("button", { name: "Copy the line" })).toBeVisible();
    await expect(notice.getByRole("button", { name: "Copy the commands" })).toBeVisible();
    await expectNoAxeViolations(page);
    await shot(page, `node-page-${scheme}`);
  });
}

test.describe("German (Sie) at 320 CSS px", () => {
  test.use({ locale: "de-DE", viewport: { width: 320, height: 640 } });

  // Task: TASK-0685 AC-02
  test("the row and the commands reflow without horizontal scroll", async ({ page }) => {
    await page.goto(UPDATES);
    const row = nodeRow(page);
    await expect(
      row.getByText("Dieser Knoten läuft als Docker-Image. Aktualisieren Sie ihn auf seinem Host."),
    ).toBeVisible();
    await row.scrollIntoViewIfNeeded();
    await expectNoHorizontalScroll(page);
    await shot(page, "updates-row-de-320");

    await page.goto(NODE_PAGE);
    const notice = callout(page);
    await notice.getByText("Befehle anzeigen").click();
    await expect(notice.getByText("Führen Sie das im selben Verzeichnis aus.")).toBeVisible();
    await expectNoHorizontalScroll(page);
    await expectNoAxeViolations(page);
    await notice.evaluate((element) => element.scrollIntoView({ block: "start" }));
    await shot(page, "node-page-de-320");
  });
});

for (const width of [1280, 320] as const) {
  test.describe(`pseudo-locale en-XA at ${width} px`, () => {
    test.use({ locale: "en-XA", viewport: { width, height: 800 } });

    // Task: TASK-0685 AC-02
    test("longer texts are not cut", async ({ page }) => {
      await page.goto(UPDATES);
      await expect(nodeRow(page).locator('[data-deployment="image"]')).toHaveText(
        pseudoPattern("Docker image"),
      );
      await expectNoHorizontalScroll(page);
      await expectNoTruncation(page);

      await page.goto(NODE_PAGE);
      const notice = callout(page);
      await notice.locator("summary").click();
      await expect(notice.getByText(pseudoPattern("Copy the commands"))).toBeVisible();
      await expectNoHorizontalScroll(page);
      await expectNoTruncation(page);
    });
  });
}
