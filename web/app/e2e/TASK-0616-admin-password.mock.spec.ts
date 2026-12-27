// TASK-0616 AC-05: a new password in the account form of the admin user page in
// the mock build — keyboard only through the sudo confirmation, the same save
// repeated once, focus back in the form after a cancelled dialog, and axe and
// reflow at 320 CSS px with German text in the formal "Sie".
// TASK0616_SHOTS=<dir> saves screenshots.
import { join } from "node:path";
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { MOCK_PASSWORD } from "./helpers";

const PLAYER = "/admin/users/usr_01jd0000000000000000000002?mock=servers";
const NEW = "a passphrase of several words";

async function shot(page: Page, name: string) {
  const dir = process.env.TASK0616_SHOTS;
  if (dir === undefined) return;
  await waitForAnimations(page);
  await page.screenshot({ path: join(dir, `${name}.png`), fullPage: false });
}

test("a new password is set with the keyboard after sudo", async ({ page }) => {
  await page.goto(PLAYER);
  const form = page.getByRole("form", { name: "Account" });
  await form.getByRole("checkbox", { name: /Set a new password/ }).focus();
  await page.keyboard.press("Space");
  await form.getByLabel("New password", { exact: true }).focus();
  await page.keyboard.type(NEW);
  await form.getByLabel("Repeat the new password", { exact: true }).focus();
  await page.keyboard.type(NEW);
  await expectNoAxeViolations(page);
  await page.keyboard.press("Enter");

  // Cancelled: nothing saved, the focus is back in the form, the input stays.
  const dialog = page.getByRole("dialog", { name: "Confirm it is you" });
  await expect(dialog).toBeVisible();
  await expect(
    dialog.getByLabel("Password", { exact: true }).and(page.locator("input[type=password]")),
  ).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(form.getByRole("alert")).toHaveText("Not saved: your identity was not confirmed.");
  await expect(form.getByLabel("New password", { exact: true })).toHaveValue(NEW);
  await expect(form.locator(":focus")).toHaveCount(1);

  await form.getByLabel("Repeat the new password", { exact: true }).focus();
  await page.keyboard.press("Enter");
  await expect(dialog).toBeVisible();
  await expect(
    dialog.getByLabel("Password", { exact: true }).and(page.locator("input[type=password]")),
  ).toBeFocused();
  await page.keyboard.type(MOCK_PASSWORD);
  await page.keyboard.press("Enter");
  await expect(dialog).toBeHidden();
  await expect(form.getByText("The account of player was saved.")).toBeVisible();
  await expect(form.getByLabel("New password", { exact: true })).toHaveCount(0);
});

test.describe("reflow at 320 CSS px with German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  test("the password fields, their errors and the sudo dialog", async ({ page }) => {
    await page.goto(PLAYER);
    const form = page.getByRole("form", { name: "Konto" });
    await form.getByRole("checkbox", { name: /Neues Passwort festlegen/ }).check();
    const password = form.getByLabel("Neues Passwort", { exact: true });
    await password.fill("kurz");
    await form.getByLabel("Neues Passwort wiederholen", { exact: true }).fill("anders");
    await form.getByRole("button", { name: "Konto speichern" }).click();
    await expect(password).toBeFocused();
    await expect(password).toHaveAttribute("aria-invalid", "true");
    await expectNoHorizontalScroll(page);
    await expectNoAxeViolations(page);
    await shot(page, "password-errors-de-320");

    await password.fill(NEW);
    await form.getByLabel("Neues Passwort wiederholen", { exact: true }).fill(NEW);
    await form.getByRole("button", { name: "Konto speichern" }).click();
    const dialog = page.getByRole("dialog", { name: "Bestätigen Sie, dass Sie es sind" });
    await expect(dialog).toBeVisible();
    await waitForAnimations(page);
    await expectNoHorizontalScroll(page);
    await expectNoAxeViolations(page);
    await shot(page, "password-sudo-de-320");
  });
});
