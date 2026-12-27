// TASK-0591: a server's own picture from upload to removal, and the
// documentation of the panel's API: axe in light and dark, the main path by
// keyboard, German text at 320 CSS px.
//
// HALVO_SHOTS=<dir> also writes screenshots (1280 and 390 px, light and dark).
import { fileURLToPath } from "node:url";
import { expect, type Locator, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { pressButton, recordCspViolations } from "./helpers";

const SERVER = "srv_01jd0000000000000000000001";
const PICTURE = fileURLToPath(new URL("../src/assets/alpenglow/tile-cabin.webp", import.meta.url));
const SHOTS = process.env.HALVO_SHOTS;

const operation = (page: Page, id: string) => page.locator(`[data-operation="${id}"]`);

/** The state in both color schemes: axe, then the screenshots. */
async function check(page: Page, name: string, shown: Page | Locator = page) {
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme });
    await waitForAnimations(page);
    await expectNoAxeViolations(page);
    if (SHOTS === undefined) continue;
    for (const width of [1280, 390]) {
      await page.setViewportSize({ width, height: 844 });
      await waitForAnimations(page);
      await shown.screenshot({ path: `${SHOTS}/${name}-${colorScheme}-${width}.png` });
    }
    await page.setViewportSize({ width: 1280, height: 800 });
  }
}

// Task: TASK-0591 AC-01
test("a server's picture: upload, preview, removal and the drawn tile", async ({ page }) => {
  await page.goto(`/servers/${SERVER}/settings?mock=servers`);
  const section = page.locator("#server-picture");
  const header = page.locator('img[data-slot="server-thumb"]').first();
  await expect(section.locator("[data-picture=none]")).toBeVisible();
  const tile = await header.getAttribute("src");

  await section.locator('input[type="file"]').setInputFiles({
    name: "notes.txt",
    mimeType: "text/plain",
    buffer: Buffer.from("no picture"),
  });
  await expect(section.getByRole("alert")).toHaveText("Choose a PNG, JPEG, WebP or GIF file.");

  await section.locator('input[type="file"]').setInputFiles(PICTURE);
  await expect(section.locator("[data-picture=own] img")).toBeVisible();
  await expect(header).toHaveAttribute("src", new RegExp(`/api/client/servers/${SERVER}/icon`));

  await pressButton(page, "Remove the picture");
  const dialog = page.getByRole("alertdialog", { name: "Remove the picture?" });
  await dialog.getByRole("button", { name: "Remove the picture" }).focus();
  await page.keyboard.press("Enter");
  await expect(section.locator("[data-picture=none]")).toBeVisible();
  await expect(header).toHaveAttribute("src", tile ?? "");
  await expect(section.getByRole("button", { name: "Upload a picture" })).toBeFocused();
});

test.describe("API documentation", () => {
  // Task: TASK-0591 AC-02
  test("from the key page to one request, by keyboard", async ({ page }) => {
    const violations = await recordCspViolations(page);
    await page.goto("/account/api-keys?mock=servers");
    await page.getByRole("link", { name: "All requests of the API" }).focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("heading", { level: 1, name: "API documentation" })).toBeFocused();
    await expect(operation(page, "listServers")).toBeVisible();
    await check(page, "api-docs-list");

    await page.getByRole("searchbox", { name: "Address, name, permission or error" }).focus();
    await page.keyboard.type("server.power.stop");
    await page.keyboard.press("Enter");
    await expect(page.getByRole("status").filter({ hasText: /requests? shown/ })).toBeVisible();
    await expect(operation(page, "listServers")).toHaveCount(0);
    const power = operation(page, "powerServer");
    await power.getByRole("button", { name: /^Start, stop, restart or kill/ }).focus();
    await page.keyboard.press("Enter");
    await expect(
      power.locator("[data-part]").filter({ hasText: /^Permission of the key/ }),
    ).toContainText("server.power.stop");
    await power
      .locator("summary")
      .filter({ hasText: /^Show \d+ possible errors$/ })
      .focus();
    await page.keyboard.press("Enter");
    await expect(power.getByRole("cell", { name: /^node_offline/ })).toBeVisible();
    await expect(page).toHaveURL(/q=server\.power\.stop&op=powerServer/);
    await check(page, "api-docs-request", power);
    expect(await violations()).toEqual([]);
  });

  // Task: TASK-0591 AC-02
  test("a link opens its request of the admin API in view; nested fields open", async ({
    page,
  }) => {
    await page.goto("/api-docs?mock=servers&api=application&op=createServer");
    const entry = operation(page, "createServer");
    await expect(entry).toBeInViewport();
    await expect(entry.getByRole("heading", { level: 3 })).toBeInViewport();
    await entry.getByText("Fields of limits").click();
    await expect(entry.locator('[data-field="limits"] [data-field]').first()).toBeVisible();
    // Two open requests have the same headings: axe looks at both.
    const list = operation(page, "listAdminServers");
    await list.getByRole("button").first().click();
    await expect(list.getByRole("heading", { level: 4, name: "Errors" })).toBeVisible();
    await check(page, "api-docs-create-server", entry);
  });

  // Task: TASK-0591 AC-02
  test("the document is no part of the pages before it is needed", async ({ page }) => {
    const large: string[] = [];
    page.on("response", async (response) => {
      if (!response.url().endsWith(".js")) return;
      const text = await response.text().catch(() => "");
      if (text.includes("powerServer")) large.push(response.url());
    });
    await page.goto("/account/api-keys?mock=servers");
    await expect(page.getByRole("link", { name: "All requests of the API" })).toBeVisible();
    await page.waitForLoadState("networkidle");
    const before = large.length;
    await page.getByRole("link", { name: "All requests of the API" }).click();
    await expect(operation(page, "listServers")).toBeVisible();
    expect(large.length).toBeGreaterThan(before);
  });

  test.describe("German at 320 CSS px", () => {
    test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

    // Task: TASK-0591 AC-02
    for (const [api, id] of [
      ["client", "createSchedule"],
      ["application", "createServer"],
    ] as const) {
      test(`no horizontal scroll with ${id} fully open`, async ({ page }) => {
        await page.goto(`/api-docs?mock=servers&api=${api}&op=${id}`);
        const entry = operation(page, id);
        await expect(
          entry.getByRole("heading", { level: 4, name: "Beispiel mit curl" }),
        ).toBeVisible();
        await expectNoHorizontalScroll(page);
        const closed = entry.locator("details:not([open]) > summary");
        for (let left = 12; left > 0 && (await closed.count()) > 0; left -= 1) {
          await closed.first().click();
        }
        await expectNoHorizontalScroll(page);
        await waitForAnimations(page);
        await expectNoAxeViolations(page);
        const main = (await page.locator("main").textContent()) ?? "";
        expect(main).not.toMatch(/\b(du|dein|deine|dich|dir)\b/i);
        if (SHOTS !== undefined) await entry.screenshot({ path: `${SHOTS}/de-${id}-320.png` });
      });
    }
  });
});
