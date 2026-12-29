// TASK-0328 (threat T-D10): the add-node dialog and the node page warn,
// without blocking, while a node's public URL uses the panel's host name
// (here: the mock preview's own host, localhost, on another port). The why
// and the fix sit behind a closed "How to fix this" disclosure that opens with
// the keyboard. Axe in both colour schemes, reflow at 320 CSS px with German
// text (Sie).
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";

const ADD = /^(Add a node|Knoten hinzufügen)$/;
const DOCS =
  "https://github.com/halvo-dev/halvo/blob/main/docs/operator/tls-and-domains.md#panel-and-nodes-on-different-host-names";

async function openAddDialog(page: Page) {
  await page.goto("/admin/nodes?mock=nodes-3");
  await page.getByRole("button", { name: ADD }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toBeVisible();
  await waitForAnimations(page);
  return dialog;
}

/** Fills the dialog's URL field (in any locale: it is the only url input). */
async function typeUrl(page: Page, value: string) {
  const url = page.getByRole("dialog").locator("input[name=public_url]");
  await url.fill(value);
  return url;
}

for (const colorScheme of ["light", "dark"] as const) {
  test.describe(colorScheme, () => {
    test.use({ viewport: { width: 1280, height: 800 } });

    // Task: TASK-0328 AC-01
    // Task: TASK-0328 AC-03
    test("the add-node dialog warns while the URL uses the panel host", async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      const dialog = await openAddDialog(page);
      const warning = dialog.locator("[data-same-host-warning]");

      const url = await typeUrl(page, "https://node1.example.com:8443");
      await expect(warning).toHaveCount(0);

      await typeUrl(page, "https://LOCALHOST.:8443");
      await expect(warning).toHaveAttribute("data-same-host-warning", "remote");
      await expect(warning).toContainText("This node uses the panel's host name localhost");
      await expect(warning).not.toHaveAttribute("role", /.+/);
      const describedBy = (await url.getAttribute("aria-describedby")) ?? "";
      expect(describedBy.split(" ")).toContain(await warning.getAttribute("id"));
      // Not blocking.
      await expect(dialog.getByRole("button", { name: "Create node" })).toBeEnabled();
      await waitForAnimations(page);
      await expectNoAxeViolations(page);

      // The disclosure is closed and opens with the keyboard.
      const summary = warning.getByText("How to fix this");
      const link = warning.getByRole("link", { name: /Panel and nodes on different host names/ });
      await expect(link).toBeHidden();
      await summary.focus();
      await page.keyboard.press("Enter");
      await expect(link).toBeVisible();
      await expect(link).toHaveAttribute("href", DOCS);
      await expect(warning).toContainText("node.sh --local");
      await waitForAnimations(page);
      await expectNoAxeViolations(page);
    });

    // Task: TASK-0328 AC-01
    // Task: TASK-0328 AC-03
    test("the node page warns for a node on the panel host", async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      const dialog = await openAddDialog(page);
      await dialog.locator("input[name=name]").fill("same-host");
      await typeUrl(page, "https://localhost:8443");
      await dialog.getByRole("button", { name: "Create node" }).click();
      await expect(dialog.getByTestId("install-command")).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(dialog).toBeHidden();

      await page.getByRole("link", { name: "same-host", exact: true }).first().click();
      await expect(page.getByRole("heading", { level: 1, name: "same-host" })).toBeVisible();
      const warning = page.locator("[data-same-host-warning=remote]");
      await expect(warning).toBeVisible();
      await expect(warning).toContainText(
        "The node receives your panel session with every console and file request.",
      );
      await waitForAnimations(page);
      await expectNoAxeViolations(page);
    });
  });
}

test.describe("reflow", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  // Task: TASK-0328 AC-01
  // Task: TASK-0328 AC-03
  test("320 CSS px, German (Sie), disclosure open", async ({ page }) => {
    const dialog = await openAddDialog(page);
    await typeUrl(page, "https://localhost:8443");
    const warning = dialog.locator("[data-same-host-warning=remote]");
    await expect(warning).toContainText("Dieser Knoten nutzt den Hostnamen des Panels localhost");
    await expect(warning).toContainText("Ihre Panel-Sitzung");
    await warning.getByText("So beheben Sie das").click();
    await expect(warning).toContainText("Geben Sie dem Knoten einen eigenen Hostnamen");
    await expectNoHorizontalScroll(page);
    const box = await warning.boundingBox();
    const viewport = page.viewportSize();
    expect(box).not.toBeNull();
    expect((box?.x ?? 0) + (box?.width ?? 0)).toBeLessThanOrEqual(viewport?.width ?? 0);
    await waitForAnimations(page);
    await expectNoAxeViolations(page);
  });
});
