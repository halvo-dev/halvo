// TASK-0703: a list rule holds up to 256 values. The variable field of a server
// and the egg editor stay usable with that many, from the keyboard and at 320
// CSS px, in both languages and colour schemes.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";

const STARTUP = "/servers/srv_01jd0000000000000000000001/startup?mock=eggs-long-list";
const EDITOR = "/admin/eggs/egg_01jd0000000000000000000002?mock=eggs-long-list&tab=variables";

const buildType = (page: Page) => page.locator('[data-variable="BUILD_TYPE"] select');
const values = (page: Page) => page.getByRole("group", { name: "Allowed values" });

// Task: TASK-0703 AC-03
test("picks a value of a long list from the keyboard and saves it", async ({ page }) => {
  await page.goto(STARTUP);
  const select = buildType(page);
  await expect(select.locator("option")).toHaveCount(256);
  await select.focus();
  // A native list: typing goes to the value, whatever its place.
  await page.keyboard.type("map_24");
  await expect(select).toHaveValue("map_240");
  await page.getByRole("button", { name: "Save startup settings" }).focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("region", { name: "Unsaved changes" })).toBeHidden();
  await expect(select).toHaveValue("map_240");
});

// Task: TASK-0703 AC-03
test("edits a list of 256 values from the keyboard", async ({ page }) => {
  await page.goto(EDITOR);
  const list = values(page);
  const fields = list.getByRole("textbox");
  const add = list.getByRole("button", { name: "Add allowed value" });
  await expect(fields).toHaveCount(256);
  await expect(add).toBeDisabled();
  // The description stands beside the list and does not grow with it.
  const description = page.locator("li", { has: list }).last().getByLabel("Description");
  expect((await description.boundingBox())?.height).toBeLessThan(200);

  await list.getByRole("button", { name: "Remove allowed value 256" }).focus();
  await page.keyboard.press("Enter");
  await expect(fields).toHaveCount(255);
  // The focus goes to the entry before, whose row ends right above the button.
  await expect(fields.nth(254)).toBeFocused();
  await add.focus();
  await page.keyboard.press("Enter");
  await expect(fields).toHaveCount(256);
  await expect(fields.nth(255)).toBeFocused();
  await page.keyboard.type("map_new");
  await expect(fields.nth(255)).toHaveValue("map_new");
  await expect(add).toBeDisabled();
});

for (const { locale, colorScheme } of [
  { locale: "en", colorScheme: "light" },
  { locale: "de", colorScheme: "dark" },
] as const) {
  test.describe(`320 px, ${locale}, ${colorScheme}`, () => {
    test.use({ viewport: { width: 320, height: 800 }, locale, colorScheme });

    // Task: TASK-0703 AC-03
    for (const [name, path, ready] of [
      ["the variable field", STARTUP, buildType],
      ["the egg editor", EDITOR, (page: Page) => page.getByRole("textbox").nth(255)],
    ] as const) {
      test(`${name} fits the width without axe findings`, async ({ page }) => {
        await page.goto(path);
        await expect(ready(page)).toBeVisible();
        await expectNoHorizontalScroll(page);
        await expectNoAxeViolations(page);
      });
    }
  });
}
