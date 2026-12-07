// TASK-0148 FT-P1 (PRIV-NC): the account data export on /account in the mock
// build — keyboard only through the sudo confirmation to the downloaded JSON
// file, axe in light and dark, reflow at 320 CSS px with German text in the
// formal "Sie".
import { readFile } from "node:fs/promises";
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { MOCK_PASSWORD } from "./helpers";

async function confirmSudo(
  page: Page,
  labels = { title: "Confirm it is you", password: "Password" },
) {
  const dialog = page.getByRole("dialog", { name: labels.title });
  await expect(dialog).toBeVisible();
  const password = dialog
    .getByLabel(labels.password, { exact: true })
    .and(page.locator("input[type=password]"));
  await password.focus();
  await page.keyboard.type(MOCK_PASSWORD);
  await page.keyboard.press("Enter");
  await expect(dialog).toBeHidden();
}

test("exports the own data after sudo, keyboard only", async ({ page }) => {
  await page.goto("/account?mock=empty");
  const section = page.getByRole("region", { name: "Export your data" });
  const button = section.getByRole("button", { name: "Export my data" });
  await button.focus();
  const download = page.waitForEvent("download");
  await page.keyboard.press("Enter");
  await confirmSudo(page);
  const file = await download;
  expect(file.suggestedFilename()).toMatch(/^halvo-account-export-\d{4}-\d{2}-\d{2}\.json$/);
  const path = await file.path();
  const data = JSON.parse(await readFile(path, "utf8")) as {
    format: string;
    account: { username: string };
  };
  expect(data.format).toBe("halvo.account-export.v1");
  expect(data.account.username).toBe("admin");
  await expect(section.getByRole("status")).toHaveText(
    "Your data was exported. Keep the file safe: it contains personal data.",
  );
  await expect(button).toBeFocused();
  await expectNoAxeViolations(page);
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`axe: /account export section (${colorScheme})`, async ({ page }) => {
    await page.emulateMedia({ colorScheme });
    await page.goto("/account?mock=empty");
    await expect(page.getByRole("region", { name: "Export your data" })).toBeVisible();
    await expectNoAxeViolations(page);
  });
}

test.describe("reflow at 320 CSS px with German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  test("the export section after an export", async ({ page }) => {
    await page.goto("/account?mock=empty");
    const section = page.getByRole("region", { name: "Ihre Daten exportieren" });
    const download = page.waitForEvent("download");
    await section.getByRole("button", { name: "Meine Daten exportieren" }).click();
    await confirmSudo(page, { title: "Bestätigen Sie, dass Sie es sind", password: "Passwort" });
    await download;
    await expect(section.getByRole("status")).toHaveText(
      "Ihre Daten wurden exportiert. Bewahren Sie die Datei sicher auf: Sie enthält personenbezogene Daten.",
    );
    await section.scrollIntoViewIfNeeded();
    await expectNoHorizontalScroll(page);
    await expectNoAxeViolations(page);
  });
});
