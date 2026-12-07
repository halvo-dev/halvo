// TASK-0289 (page audit P-07), SPEC-0010 AC-06: the panel log viewer as a
// table of parsed records: columns, the level segments with counts, the text
// filter over the loaded lines, "only errors" for the whole day, row details
// with the other fields and the raw line behind a disclosure, the sticky
// header, the two-line rows on phones, the states, keyboard use and axe in
// both colour schemes.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";

const LOGS = "/admin/logs?mock=servers";

function viewer(page: Page) {
  return page.getByRole("region", { name: "Log lines" });
}

// AC: SPEC-0010 AC-06
test("a request record shows time, level, message, request, status and duration", async ({
  page,
}) => {
  await page.goto(LOGS);
  // TASK-0333: the cold start (app, mock worker, the list of days) first, then
  // the day's lines; one 10 s wait for both ran out on the loaded runner.
  await expect(page.getByLabel("Day", { exact: true })).toBeVisible();
  const row = viewer(page).locator('[data-line="13"]');
  await expect(row).toHaveAttribute("data-level", "error");
  const cells = row.getByRole("cell");
  await expect(cells.nth(0).locator("time")).toHaveAttribute("datetime", /T08:00:13Z$/);
  await expect(cells.nth(1)).toHaveText("Error");
  await expect(cells.nth(2)).toHaveText("node request failed");
  await expect(cells.nth(3)).toHaveText(/^GET \/api\/client\/servers\//);
  await expect(cells.nth(4)).toHaveText("502");
  await expect(cells.nth(5)).toHaveText("91 ms");
  // The raw JSON is not on screen until a row's disclosure opens.
  await expect(viewer(page)).not.toContainText('"level":');
  for (const name of ["Time", "Level", "Message", "Request", "Status", "Duration"]) {
    await expect(viewer(page).getByRole("columnheader", { name })).toBeVisible();
  }
});

// AC: SPEC-0010 AC-06
test("level segments count the loaded lines and filter them; the text filter narrows further", async ({
  page,
}) => {
  await page.goto(LOGS);
  const errors = page.locator("[data-segment=error]");
  await expect(page.locator("[data-segment=all]")).toContainText("500");
  const count = Number((await errors.textContent())?.replace(/\D/g, ""));
  expect(count).toBeGreaterThan(0);
  await errors.click();
  await expect(page.getByRole("radio", { name: /^Error/ })).toBeChecked();
  await expect(page.locator("[data-fact=line-count]")).toHaveText(
    `${count} of 500 loaded lines match.`,
  );
  const levels = await viewer(page)
    .locator("[data-line]")
    .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-level")));
  expect(new Set(levels)).toEqual(new Set(["error"]));

  await page.locator("[data-segment=all]").click();
  await page.getByRole("searchbox", { name: "Search the loaded lines" }).fill("ONERROR=ALERT");
  await page.keyboard.press("Enter");
  await expect(page.locator("[data-fact=line-count]")).toHaveText("1 of 500 loaded lines match.");
  await expect(viewer(page).locator("[data-line]")).toHaveCount(1);
  await expect(page.locator("main img")).toHaveCount(0);

  await page.getByRole("searchbox", { name: "Search the loaded lines" }).fill("no such line");
  await page.keyboard.press("Enter");
  await expect(page.locator("[data-empty=filter]")).toBeVisible();
  await page.getByRole("button", { name: "Reset filters" }).click();
  await expect(page.locator("[data-fact=line-count]")).toHaveText(
    "500 lines loaded, more available.",
  );
});

// AC: SPEC-0010 AC-06
test("only errors loads the errors of the whole day", async ({ page }) => {
  await page.goto(LOGS);
  await page.getByRole("checkbox", { name: "Only errors (whole day)" }).check();
  await expect(page.locator("[data-fact=line-count]")).toHaveText("150 lines.");
  await expect(page.locator("[data-segment=error]")).toContainText("150");
});

// AC: SPEC-0010 AC-06
test("keyboard: a row opens its details, the raw line sits behind a disclosure", async ({
  page,
}) => {
  await page.goto(LOGS);
  const toggle = viewer(page).locator('[data-line="1"] [data-row-toggle]');
  await toggle.focus();
  await page.keyboard.press("Enter");
  await expect(toggle).toHaveAttribute("aria-expanded", "true");
  const details = viewer(page).locator('[data-details="1"]');
  await expect(details.locator("[data-fields]")).toContainText('"client_ip": "203.0.113.24"');
  await expect(details.locator("[data-whole-line]")).toBeHidden();
  await details.locator("summary").focus();
  await page.keyboard.press("Enter");
  await expect(details.locator("[data-whole-line]")).toContainText('"level":"INFO"');
  // The rows after the open one move down by its details, not under them.
  const detailsBox = await details.boundingBox();
  const nextBox = await viewer(page).locator('[data-line="2"]').boundingBox();
  expect(detailsBox).not.toBeNull();
  expect(nextBox).not.toBeNull();
  if (detailsBox !== null && nextBox !== null) {
    expect(nextBox.y).toBeGreaterThanOrEqual(detailsBox.y + detailsBox.height - 1);
  }
  await toggle.focus();
  await page.keyboard.press("Space");
  await expect(toggle).toHaveAttribute("aria-expanded", "false");
  await expect(details).toHaveCount(0);
});

// AC: SPEC-0010 AC-06
test("the column header stays at the top while the lines scroll", async ({ page }) => {
  await page.goto(LOGS);
  const region = viewer(page);
  await expect(region.locator('[data-line="0"]')).toBeVisible();
  await region.evaluate((element) => {
    element.scrollTop = 4000;
  });
  await expect(region.locator('[data-line="0"]')).toHaveCount(0);
  const header = region.locator("thead");
  const regionBox = await region.boundingBox();
  const headerBox = await header.boundingBox();
  expect(regionBox).not.toBeNull();
  expect(headerBox).not.toBeNull();
  if (regionBox !== null && headerBox !== null) {
    expect(Math.abs(headerBox.y - regionBox.y)).toBeLessThanOrEqual(2);
  }
});

test.describe("on a phone", () => {
  test.use({ viewport: { width: 390, height: 844 }, locale: "de-DE" });

  // AC: SPEC-0010 AC-06
  test("rows take two lines without the request column, the page never scrolls sideways", async ({
    page,
  }) => {
    await page.goto(LOGS);
    const region = page.getByRole("region", { name: "Protokollzeilen" });
    await expect(region).toHaveAttribute("data-layout", "narrow");
    const row = region.locator('[data-line="13"]');
    await expect(row.locator("td").nth(3)).toBeHidden();
    await expect(row.locator("td").nth(2)).toBeVisible();
    await expectNoHorizontalScroll(page);
  });
});

test.describe("states", () => {
  // AC: SPEC-0010 AC-06
  test("loading shows the table shape, an error says what failed and offers a retry", async ({
    page,
  }) => {
    await page.goto("/admin/logs?mock=loading");
    await expect(
      page.getByRole("status").filter({ hasText: "Loading the log days…" }),
    ).toBeAttached();
    await expect(page.locator("[data-slot=loading-frame]")).toBeVisible();
    await page.goto("/admin/logs?mock=error");
    await expect(page.getByText("The log days could not be loaded")).toBeVisible();
    await expect(page.getByRole("button", { name: "Try again" })).toBeVisible();
  });
});

for (const colorScheme of ["light", "dark"] as const) {
  test.describe(`axe (${colorScheme})`, () => {
    test.use({ colorScheme });

    // AC: SPEC-0010 AC-06
    test("the viewer with an open row, the segments and the filter", async ({ page }) => {
      await page.goto(LOGS);
      await page.locator("[data-segment=warn]").click();
      const first = viewer(page).locator("[data-row-toggle]").first();
      await first.click();
      await viewer(page).locator("[data-details] summary").click();
      await expect(viewer(page).locator("[data-details] [data-whole-line]")).toBeVisible();
      await expectNoAxeViolations(page);
    });

    // AC: SPEC-0010 AC-06
    test("an error row and the empty states", async ({ page }) => {
      await page.goto(LOGS);
      await page.locator("[data-segment=error]").click();
      await expect(viewer(page).locator("[data-level=error]").first()).toBeVisible();
      await expectNoAxeViolations(page);
      await page.getByRole("searchbox", { name: "Search the loaded lines" }).fill("no such line");
      await page.keyboard.press("Enter");
      await expect(page.locator("[data-empty=filter]")).toBeVisible();
      await expectNoAxeViolations(page);
    });
  });
}
