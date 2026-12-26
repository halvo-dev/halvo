import { expect, type Locator, type Page, test } from "@playwright/test";

// Radio buttons and checkboxes share one rule in styles.css. A radio stays
// round with a dot, a checkbox square with a tick: the shared rule must never
// win over the radio's own.

const LOBBY = "srv_01jd0000000000000000000001";

const look = (input: Locator) =>
  input.evaluate((element) => {
    const own = getComputedStyle(element);
    const mark = getComputedStyle(element, "::before");
    return {
      width: own.width,
      radius: own.borderTopLeftRadius,
      markRadius: mark.borderTopLeftRadius,
      markShape: mark.clipPath,
      mark: mark.visibility,
    };
  });

async function openWithControls(page: Page) {
  await page.goto("/servers?mock=servers");
  await expect(page.locator("[data-server-row]").first()).toBeVisible();
  // One of each, in every state, on the page's own styles.
  await page.evaluate(() => {
    const box = document.createElement("form");
    for (const type of ["checkbox", "radio"]) {
      for (const state of ["off", "on", "disabled", "mixed"]) {
        const input = document.createElement("input");
        input.type = type;
        input.name = `${type}-${state}`;
        input.setAttribute("aria-label", `${type} ${state}`);
        input.checked = state === "on" || state === "disabled";
        input.disabled = state === "disabled";
        input.indeterminate = state === "mixed";
        box.append(input, " ");
      }
    }
    document.querySelector("main")?.prepend(box);
  });
}

for (const theme of ["dark", "light"] as const) {
  test(`draws radios round with a dot and checkboxes square with a tick (${theme})`, async ({
    page,
  }) => {
    await page.addInitScript((value) => localStorage.setItem("halvo.theme", value), theme);
    await openWithControls(page);
    await expect(page.locator("html")).toHaveClass(
      theme === "dark" ? /\bdark\b/ : /^(?!.*\bdark\b)/,
    );
    const at = (name: string) => look(page.getByLabel(name, { exact: true }));

    for (const state of ["on", "disabled"]) {
      expect(await at(`radio ${state}`)).toEqual({
        width: "16px",
        radius: "50%",
        markRadius: "50%",
        markShape: "none",
        mark: "visible",
      });
      const checkbox = await at(`checkbox ${state}`);
      expect(checkbox).toMatchObject({ width: "16px", radius: "4px", mark: "visible" });
      expect(checkbox.markShape).toContain("polygon");
    }
    expect(await at("radio off")).toMatchObject({ radius: "50%", mark: "hidden" });
    expect(await at("checkbox off")).toMatchObject({ radius: "4px", mark: "hidden" });
    const mixed = await at("checkbox mixed");
    expect(mixed).toMatchObject({ radius: "4px", mark: "visible" });
    expect(mixed.markShape).toContain("inset");
  });
}

test("draws the chosen format of a new webhook as a radio button", async ({ page }) => {
  await page.goto(`/servers/${LOBBY}/webhooks/new?mock=servers`);
  const chosen = page.locator('input[type="radio"]:checked').first();
  await expect(chosen).toBeVisible();
  expect(await look(chosen)).toMatchObject({ radius: "50%", markShape: "none", mark: "visible" });
});

test("leaves the controls to the browser in forced colours", async ({ page }) => {
  await page.emulateMedia({ forcedColors: "active" });
  await openWithControls(page);
  for (const name of ["radio on", "checkbox on"]) {
    const appearance = await page
      .getByLabel(name, { exact: true })
      .evaluate((element) => getComputedStyle(element).appearance);
    expect(appearance).not.toBe("none");
  }
});
