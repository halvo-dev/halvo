import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";
import { expectNoAxeViolations } from "../../../web/app/e2e/axe";

// AC: SPEC-0015 AC-11
test("the release Axe gate rejects an unnamed button", async ({ page }) => {
  await page.setContent(
    await readFile(new URL("./fixtures/violation.html", import.meta.url), "utf8"),
  );
  await expect(expectNoAxeViolations(page)).rejects.toThrow(/button-name/);
});

test("the same fixture with a named button passes", async ({ page }) => {
  const html = await readFile(new URL("./fixtures/violation.html", import.meta.url), "utf8");
  await page.setContent(
    html.replace('<button type="button"></button>', '<button type="button">Continue</button>'),
  );
  await expectNoAxeViolations(page);
});
