import { readFile } from "node:fs/promises";
import { test } from "@playwright/test";
import { expectNoAxeViolations } from "../../../../web/app/e2e/axe";

test("the seeded unnamed button fails the real accessibility assertion", async ({ page }) => {
  await page.setContent(await readFile(new URL("./violation.html", import.meta.url), "utf8"));
  await expectNoAxeViolations(page);
});
