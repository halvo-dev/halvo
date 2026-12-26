// TASK-0571: pictures of servers and eggs. The panel downloads, checks and
// stores a picture; the page shows only the panel's own copy. In the mock an
// address with "blocked" is refused, every other one gives a small picture.
import { fileURLToPath } from "node:url";
import { expect, type Locator, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { recordCspViolations } from "./helpers";
import { expectNoTruncation } from "./layout";

const SERVER = "srv_01jd0000000000000000000001";
const SETTINGS = `/servers/${SERVER}/settings?mock=servers`;
const EGGS = "/admin/eggs?mock=eggs-many";
/** One of Halvo's own drawings, no game art. */
const PICTURE = fileURLToPath(new URL("../src/assets/alpenglow/tile-cabin.webp", import.meta.url));

function section(page: Page): Locator {
  return page.locator("#server-picture");
}

async function upload(area: Locator): Promise<void> {
  await area.locator('input[type="file"]').setInputFiles(PICTURE);
  await expect(area.locator('[data-picture="own"] img')).toBeVisible();
}

test.describe("pictures of servers and eggs", () => {
  // Task: TASK-0571
  test("an uploaded picture shows in the header and in the server list", async ({ page }) => {
    const violations = await recordCspViolations(page);
    await page.goto(SETTINGS);
    await upload(section(page));
    const stored = new RegExp(`/api/client/servers/${SERVER}/icon\\?v=`);
    await expect(page.locator(`img[data-slot="server-thumb"]`).first()).toHaveAttribute(
      "src",
      stored,
    );
    await page.locator('nav a[href="/"], nav a[href="/servers"]').first().click();
    const thumbs = page.locator('main img[data-slot="server-thumb"]');
    await expect(thumbs.and(page.locator(`[src*="${SERVER}"]`)).first()).toBeVisible();
    expect(await violations()).toEqual([]);
  });

  // Task: TASK-0571
  test("a refused address says so at the field; the keyboard is enough", async ({ page }) => {
    await page.goto(SETTINGS);
    const address = section(page).getByRole("textbox", { name: "Picture from an address" });
    await address.fill("https://blocked.example.com/a.png");
    await address.press("Enter");
    await expect(section(page).getByRole("alert")).toBeVisible();
    await expect(address).toHaveAttribute("aria-invalid", "true");
    await address.fill("https://example.com/a.png");
    await expect(section(page).getByRole("alert")).toHaveCount(0);
    await address.press("Enter");
    await expect(section(page).getByText("The picture was saved.")).toBeVisible();
    await expect(address).toHaveValue("");
  });

  // Task: TASK-0571
  test("the egg list offers the pictures of known games", async ({ page }) => {
    await page.goto(EGGS);
    await expect(page.locator("[data-egg]")).toHaveCount(12);
    const offer = page.locator("[data-missing-pictures]");
    const count = Number(await offer.getAttribute("data-missing-pictures"));
    expect(count).toBeGreaterThan(0);
    await offer.getByRole("button", { name: "Use the pictures" }).click();
    await expect(offer.getByRole("status")).toHaveText(/^\d+ pictures? (was|were) saved\.$/);
    await expect(page.locator('[data-slot="egg-picture"]')).toHaveCount(count);
  });

  for (const scheme of ["dark", "light"] as const) {
    // Task: TASK-0571
    test(`axe (${scheme}): settings section, egg list and egg sheet`, async ({ page }) => {
      await page.emulateMedia({ colorScheme: scheme });
      await page.goto(SETTINGS);
      await upload(section(page));
      await expectNoAxeViolations(page);
      await page.goto(EGGS);
      await expect(page.locator("[data-missing-pictures]")).toBeVisible();
      await expectNoAxeViolations(page);
      await page.locator("[data-card-link]").first().click();
      await page.getByRole("button", { name: "Picture", exact: true }).click();
      await expect(page.getByRole("dialog").locator("[data-picture]")).toBeVisible();
      await expectNoAxeViolations(page);
    });
  }
});

test.describe("pictures at 320 CSS px with German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  // Task: TASK-0571
  test("no horizontal scroll and no clipped text", async ({ page }) => {
    await page.goto(SETTINGS);
    await upload(section(page));
    await expectNoHorizontalScroll(page);
    await expectNoTruncation(page);
    await page.goto(EGGS);
    await page.locator("[data-card-link]").first().click();
    await page.getByRole("button", { name: "Bild", exact: true }).click();
    await expect(page.getByRole("dialog").locator("[data-picture]")).toBeVisible();
    await expectNoHorizontalScroll(page);
    await expectNoTruncation(page);
  });
});
