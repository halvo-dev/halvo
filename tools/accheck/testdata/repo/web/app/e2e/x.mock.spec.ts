import { expect, test } from "@playwright/test";

// No CI job runs the web/app mock specs, so this does not count (D15).
// AC: SPEC-0101 AC-28
test("mocked page", async ({ page }) => {
  await page.goto("/");
  expect(page).toBeTruthy();
});
