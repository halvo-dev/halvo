// Long lists of the administration and the account on a phone: a row is its
// name, one wrapping line of values and its actions in the corner. Nothing is
// lost: what the row leaves out stands in its details, a failed or incomplete
// backup stays marked in the row, and every action is reachable by touch.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { truncatedTexts } from "./layout";

const LISTS = [
  ["backups", "/admin/backups?mock=servers", "[data-backup]"],
  ["backup targets", "/admin/backups/targets?mock=servers", "[data-target]"],
  ["database hosts", "/admin/database-hosts?mock=servers", "[data-host]"],
  ["transfers", "/admin/transfers?mock=transfers&state=all", "[data-transfer]"],
  ["webhooks", "/admin/webhooks?mock=servers", "[data-webhook]"],
  [
    "webhook deliveries",
    "/servers/srv_01jd0000000000000000000001/webhooks/whk_01jd0000000000000000000001?mock=servers",
    "[data-delivery]",
  ],
  ["API keys", "/account/api-keys?mock=servers", "[data-api-key]"],
  ["SSH keys", "/account/ssh-keys?mock=servers", "[data-ssh-key]"],
] as const;

/** Buttons that lie on the name or on a value of the row, or that are too small for a finger. */
async function touchProblems(page: Page, row: string): Promise<string[]> {
  return page.locator(row).evaluateAll((rows) =>
    rows.flatMap((element) => {
      const controls = [...element.querySelectorAll<HTMLElement>("button, a")].filter(
        (control) => control.getClientRects().length > 0,
      );
      const name = element.querySelector("th span, th a")?.getBoundingClientRect();
      const problems: string[] = [];
      const lines: DOMRect[] = [];
      for (const cell of element.querySelectorAll("td")) {
        const texts = document.createTreeWalker(cell, NodeFilter.SHOW_TEXT);
        for (let text = texts.nextNode(); text !== null; text = texts.nextNode()) {
          if (text.parentElement?.closest("button, a, .sr-only") != null) continue;
          const range = document.createRange();
          range.selectNodeContents(text);
          lines.push(...range.getClientRects());
        }
      }
      for (const control of controls) {
        const box = control.getBoundingClientRect();
        const label = control.getAttribute("aria-label") ?? control.textContent ?? "";
        if (control.tagName === "BUTTON" && (box.width < 40 || box.height < 40)) {
          problems.push(`small: ${label}`);
        }
        if (
          control.closest("th") === null &&
          name !== undefined &&
          box.left < name.right - 1 &&
          name.left < box.right - 1 &&
          box.top < name.bottom - 1 &&
          name.top < box.bottom - 1
        ) {
          problems.push(`on the name: ${label}`);
        }
        const covers = lines.some(
          (line) =>
            box.left < line.right - 1 &&
            line.left < box.right - 1 &&
            box.top < line.bottom - 1 &&
            line.top < box.bottom - 1,
        );
        if (control.tagName === "BUTTON" && covers) problems.push(`on a value: ${label}`);
      }
      return problems;
    }),
  );
}

for (const width of [390, 320]) {
  test.describe(`rows at ${width} px`, () => {
    test.use({
      viewport: { width, height: 844 },
      hasTouch: true,
      isMobile: true,
      locale: "de-DE",
    });

    for (const [name, path, row] of LISTS) {
      test(`${name}: short rows, nothing cut or covered`, async ({ page }) => {
        await page.goto(path);
        const rows = page.locator(row);
        await expect(rows.first()).toBeVisible();
        await expectNoHorizontalScroll(page);
        // The bar on top may shorten the page name at 320 px; the title below it is whole.
        const title = await page.getByRole("heading", { level: 1 }).textContent();
        expect((await truncatedTexts(page)).filter((text) => text !== `p: ${title}`)).toEqual([]);
        expect(await touchProblems(page, row)).toEqual([]);
      });
    }
  });
}

test.describe("backups on a phone", () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true });

  test("a row is short, keeps its marks, and its details hold the rest", async ({ page }) => {
    await page.goto("/admin/backups?mock=servers");
    const row = (name: string) => page.locator("[data-backup]", { hasText: name });
    const plain = row("Before the 1.21 update");
    await expect(plain).toBeVisible();
    // It was one block of 240 px per backup.
    expect((await plain.boundingBox())?.height).toBeLessThan(90);
    // State, server, size and time stay in the row; missing values are left out.
    await expect(plain).toContainText("Lobby");
    await expect(plain).toContainText("1 GiB");
    await expect(plain.locator("time")).toBeVisible();
    await expect(row("Before the weekend event").getByText("–").first()).toBeHidden();
    await expect(row("Nightly").getByText("Failed", { exact: true })).toBeVisible();
    await expect(row("Nightly").locator("[data-row-flag]")).toBeVisible();
    await expect(row("With unreadable files").getByText("Incomplete")).toBeVisible();
    await expect(page.locator("[data-node-lost]").getByRole("button")).toBeVisible();

    await plain.getByRole("button", { name: /^Details of/ }).tap();
    const details = page.locator('[data-slot="backup-details"]');
    for (const label of ["Target", "Files", "Duration"]) {
      await expect(details.getByText(label, { exact: true })).toBeVisible();
    }
    await expectNoAxeViolations(page);

    await plain.getByRole("button", { name: /^Actions for/ }).tap();
    await expect(page.getByRole("menuitem", { name: "Restore into a server" })).toBeVisible();
    await expect(page.getByRole("menuitem", { name: /^Delete/ })).toBeVisible();
  });

  test("the answer of a redelivery stands in the row, not on a value", async ({ page }) => {
    await page.goto(
      "/servers/srv_01jd0000000000000000000001/webhooks/whk_01jd0000000000000000000001?mock=servers",
    );
    const row = page.locator("[data-delivery]", { hasText: "Failed" }).first();
    await row.getByRole("button", { name: "Redeliver" }).tap();
    const answer = page.getByText("A new delivery was queued.");
    await expect(answer).toBeVisible();
    const covered = await answer.evaluate((element) => {
      const box = element.getBoundingClientRect();
      const values = [...(element.closest("tr")?.children ?? [])]
        .filter((cell) => !cell.contains(element) && cell.getClientRects().length > 0)
        .map((cell) => cell.getBoundingClientRect());
      return values.some((value) => value.top < box.bottom - 1 && box.top < value.bottom - 1);
    });
    expect(covered).toBe(false);
  });

  test("the details of a target hold its repositories and nodes", async ({ page }) => {
    await page.goto("/admin/backups/targets?mock=servers");
    const target = page.locator("[data-target]").first();
    await target.getByRole("button", { name: /^Details of/ }).tap();
    const details = page.locator('[data-slot="target-details"]');
    await expect(details.getByText("Repositories", { exact: true })).toBeVisible();
    await expect(details.getByText("Bound nodes", { exact: true })).toBeVisible();
  });
});
