// TASK-0329: a panel update held after a failed stability watch (TASK-0317,
// mock scenario `updates-held`) reads "Update held: needs your decision" in a
// warning tone with both commands (copyable) and the operator guide, on the
// update page, its run page and in the banner; the failed rollback of
// `updates-blocked` keeps its state. Axe in both colour schemes with the
// disclosure open, the keyboard path to the copy button, reflow at 320 CSS px
// with German text (Sie).
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";

const HELD_RUN = "/admin/updates/runs/upd_01jd0000000000000000000005";

async function openDisclosure(page: Page, scope: string) {
  const summary = page.locator(`${scope} summary`);
  await summary.focus();
  await page.keyboard.press("Enter");
  await expect(page.locator(`${scope} [data-held-command=restore] code`)).toBeVisible();
}

for (const colorScheme of ["light", "dark"] as const) {
  // Task: TASK-0329 AC-03
  test(`axe: held update page (${colorScheme})`, async ({ page }) => {
    await page.emulateMedia({ colorScheme });
    await page.goto("/admin/updates?mock=updates-held");
    await expect(page.locator("[data-notice=update-held]")).toBeVisible();
    await expect(page.locator("[data-notice=rollback-failed]")).toHaveCount(0);
    await expect(page.locator("[data-notice=maintenance-on]")).toBeVisible();
    await openDisclosure(page, "[data-notice=update-held]");
    await expectNoAxeViolations(page);
  });

  // Task: TASK-0329 AC-03
  test(`axe: held update run (${colorScheme})`, async ({ page }) => {
    await page.emulateMedia({ colorScheme });
    await page.goto(`${HELD_RUN}?mock=updates-held`);
    await expect(page.locator("[data-outcome=held]")).toBeVisible();
    await openDisclosure(page, "[data-outcome=held]");
    await expectNoAxeViolations(page);
  });

  // Task: TASK-0329 AC-03
  test(`axe: held update banner (${colorScheme})`, async ({ page }) => {
    await page.emulateMedia({ colorScheme });
    await page.goto("/admin?mock=updates-held");
    await expect(page.locator("[data-banner=update-held]")).toBeVisible();
    await expectNoAxeViolations(page);
  });
}

// Task: TASK-0329 AC-01
// Task: TASK-0329 AC-02
test("the held run shows its own state, the commands and the guide; no rollback step", async ({
  page,
}) => {
  await page.goto(`${HELD_RUN}?mock=updates-held`);
  const outcome = page.locator("[data-outcome=held]");
  await expect(outcome).toContainText("Update held: needs your decision");
  await expect(page.locator("[data-run-state=held]")).toHaveText(
    "Update held: needs your decision",
  );
  await expect(page.getByText("The update and its rollback failed.")).toHaveCount(0);
  await expect(page.locator('[data-step="rollback"]')).toHaveCount(0);
  await expect(page.locator('[data-step="check"]')).toHaveAttribute("data-step-progress", "failed");
  await openDisclosure(page, "[data-outcome=held]");
  await expect(outcome.locator("[data-held-command=keep] code")).toHaveText(
    "sudo halvo update resolve",
  );
  await expect(outcome.locator("[data-held-command=restore] code")).toHaveText(
    "sudo halvo update rollback --restore-database",
  );
  await expect(
    outcome.getByRole("link", { name: /Held updates in the operator guide/ }),
  ).toHaveAttribute("href", /docs\/operator\/updates\.md#a-failed-stability-watch$/);
});

// Task: TASK-0329 AC-01
test("copies the keep command with the keyboard only", async ({ page, context }) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.goto(`${HELD_RUN}?mock=updates-held`);
  await openDisclosure(page, "[data-outcome=held]");
  const copy = page.getByRole("button", { name: "Copy the command to keep version 1.1.0" });
  // From the open summary, Tab reaches the first copy button.
  await page.keyboard.press("Tab");
  await expect(copy).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page.locator("[data-held-command=keep] [data-copy-status]")).toHaveText("Copied");
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(
    "sudo halvo update resolve",
  );
});

// Task: TASK-0329 AC-02
test("a real rollback failure keeps its state", async ({ page }) => {
  await page.goto("/admin/updates?mock=updates-blocked");
  await expect(page.locator("[data-notice=rollback-failed]")).toBeVisible();
  await expect(page.locator("[data-notice=update-held]")).toHaveCount(0);
  await page.goto("/admin/updates/runs/upd_01jd0000000000000000000004?mock=updates-blocked");
  await expect(page.locator("[data-outcome=rollback_failed]")).toBeVisible();
  await expect(page.locator("[data-outcome=held]")).toHaveCount(0);
});

test.describe("reflow at 320 CSS px with German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  for (const [name, path, scope] of [
    ["update page", "/admin/updates?mock=updates-held", "[data-notice=update-held]"],
    ["run page", `${HELD_RUN}?mock=updates-held`, "[data-outcome=held]"],
  ] as const) {
    // Task: TASK-0329 AC-03
    test(name, async ({ page }) => {
      await page.goto(path);
      await expect(page.locator(scope)).toContainText(
        "Update angehalten: Ihre Entscheidung ist nötig",
      );
      await openDisclosure(page, scope);
      await expect(page.locator(scope)).toContainText("Version 1.1.0 behalten");
      await expectNoHorizontalScroll(page);
      await expectNoAxeViolations(page);
    });
  }
});
