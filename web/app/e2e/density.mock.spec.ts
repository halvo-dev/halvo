// TASK-0302: the shared density pieces of docs/design/density-and-layout.md
// in the mock build. Dialogs come in three widths (rule 7), fit their content
// up to min(85dvh, 720px) with the title and the actions in view, turn into
// bottom sheets on phones, return focus, pass axe in both schemes and keep
// long German and pseudo-locale texts whole.
import { expect, type Locator, type Page, test } from "@playwright/test";
import { pseudoPattern } from "../src/mocks/pseudo-text";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { longerLabels, longestTexts } from "./german-views";
import { expectNoLayoutFaults, expectNoTruncation, layoutFaults } from "./layout";

const LOBBY = "/servers/srv_01jd0000000000000000000001";
const ADMIN_LOBBY = "/admin/servers/srv_01jd0000000000000000000001";

async function boxOf(page: Page, dialog: Locator) {
  await expect(dialog).toBeVisible();
  await waitForAnimations(page);
  const box = await dialog.boundingBox();
  if (box === null) throw new Error("the dialog has no box");
  return box;
}

async function openResources(page: Page): Promise<Locator> {
  // TASK-0304: the resources sit on the admin server page's startup tab.
  await page.goto(`${ADMIN_LOBBY}?tab=startup&mock=servers`);
  await page.getByRole("button", { name: /^(Edit resources|Ressourcen bearbeiten)$/ }).click();
  return page.getByRole("dialog");
}

test.describe("dialog sizes at 1440×900", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  // Task: TASK-0302 AC-01
  test("a confirmation is sm, a short form md, a grouped form lg", async ({ page }) => {
    await page.goto(`${ADMIN_LOBBY}?mock=servers`);
    await page.getByRole("button", { name: "Reinstall", exact: true }).click();
    const confirm = page.getByRole("alertdialog");
    expect((await boxOf(page, confirm)).width).toBeCloseTo(400, 0);
    await page.keyboard.press("Escape");
    await expect(confirm).toHaveCount(0);

    // TASK-0306: the resources form outgrew the lg dialog and is a 640 px side sheet now.
    const resources = await openResources(page);
    const sheet = await boxOf(page, resources);
    expect(sheet.width).toBeCloseTo(640, 0);
    expect(sheet.x + sheet.width).toBeCloseTo(1440, 0);
    await page.keyboard.press("Escape");
    await expect(resources).toHaveCount(0);

    await page.goto(`${LOBBY}/databases?mock=servers`);
    await page.getByRole("button", { name: "Create database", exact: true }).click();
    expect((await boxOf(page, page.getByRole("dialog"))).width).toBeCloseTo(560, 0);
  });
});

// TASK-0306: the long form is a side sheet now (rule 7): full height, header
// and footer fixed, only the body scrolls.
test.describe("a long form at 1280×800", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  // Task: TASK-0302 AC-01
  // Task: TASK-0302 AC-03
  test("fits the viewport, keeps title and actions in view and no focused field under them", async ({
    page,
  }) => {
    const dialog = await openResources(page);
    const box = await boxOf(page, dialog);
    expect(box.height).toBeCloseTo(800, 0);
    expect(box.y).toBeGreaterThanOrEqual(0);
    expect(box.y + box.height).toBeLessThanOrEqual(800);

    // Walk every control with the keyboard up to the last action: none hides
    // under the sticky title or footer (WCAG 2.4.11), and both stay inside
    // the dialog.
    let reachedLastAction = false;
    for (let step = 0; step < 40 && !reachedLastAction; step++) {
      await page.keyboard.press("Tab");
      reachedLastAction = await page.evaluate(() => {
        const buttons = document.querySelectorAll("[data-slot=side-sheet-footer] button");
        return document.activeElement === buttons[buttons.length - 1];
      });
      const check = await page.evaluate(() => {
        const popup = document.querySelector("[data-slot=side-sheet-content]");
        const active = document.activeElement;
        if (popup === null || active === null) return "no focus";
        // Base UI's focus guards sit beside the popup and hand focus back.
        if (active.hasAttribute("data-base-ui-focus-guard")) return "ok";
        if (!popup.contains(active)) return `outside: ${active.outerHTML.slice(0, 80)}`;
        const title = popup.querySelector("[data-slot=side-sheet-header]");
        const footer = popup.querySelector("[data-slot=side-sheet-footer]");
        const p = popup.getBoundingClientRect();
        const a = active.getBoundingClientRect();
        const t = title?.getBoundingClientRect();
        const f = footer?.getBoundingClientRect();
        if (t !== undefined && (t.top < p.top - 1 || t.bottom > p.bottom + 1)) return "title out";
        if (f !== undefined && (f.top < p.top - 1 || f.bottom > p.bottom + 1)) return "footer out";
        const inTitle = title?.contains(active) === true;
        const inFooter = footer?.contains(active) === true;
        if (!inTitle && t !== undefined && a.top < t.bottom - 1)
          return `under title: ${active.outerHTML.slice(0, 80)}`;
        if (!inFooter && f !== undefined && a.bottom > f.top + 1)
          return `under footer: ${active.outerHTML.slice(0, 80)}`;
        return "ok";
      });
      expect(check).toBe("ok");
    }
    expect(reachedLastAction).toBe(true);
  });

  // Task: TASK-0302 AC-03
  test("returns focus to its trigger", async ({ page }) => {
    const dialog = await openResources(page);
    await expect(dialog).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Edit resources" })).toBeFocused();
  });

  for (const scheme of ["light", "dark"] as const) {
    // Task: TASK-0302 AC-03
    test(`passes axe with the dialog open (${scheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
      const dialog = await openResources(page);
      await expect(dialog).toBeVisible();
      await expectNoAxeViolations(page);
    });
  }
});

test.describe("on a phone", () => {
  test.use({ viewport: { width: 390, height: 844 } });

  // Task: TASK-0302 AC-01
  test("a dialog is a bottom sheet with its actions in view", async ({ page }) => {
    await page.goto(`${LOBBY}/databases?mock=servers`);
    await page.getByRole("button", { name: "Create database", exact: true }).click();
    const short = page.getByRole("dialog");
    const shortBox = await boxOf(page, short);
    expect(shortBox.x).toBe(0);
    expect(shortBox.width).toBeCloseTo(390, 0);
    expect(shortBox.y + shortBox.height).toBeCloseTo(844, 0);
    expect(shortBox.height).toBeLessThanOrEqual(844 * 0.85 + 1);
  });

  // Task: TASK-0306 AC-03
  test("a side sheet takes the whole screen with its actions in view", async ({ page }) => {
    const dialog = await openResources(page);
    const box = await boxOf(page, dialog);
    expect(box.x).toBe(0);
    expect(box.width).toBeCloseTo(390, 0);
    expect(box.height).toBeCloseTo(844, 0);
    const save = dialog.getByRole("button", { name: "Apply" });
    await expect(save).toBeInViewport();
  });
});

test.describe("reflow at 320 CSS px and 200 % zoom with the German texts", () => {
  // 640×400 at 200 % zoom is the same CSS viewport as 320×200; 320×640 covers reflow.
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  // Task: TASK-0302 AC-02
  // Task: TASK-0302 AC-03
  test("the long dialog keeps every text whole", async ({ page }) => {
    const dialog = await openResources(page);
    await expect(dialog).toContainText("Ressourcen von");
    await expectNoHorizontalScroll(page);
    await expectNoTruncation(page);
    await expect(dialog.getByRole("button", { name: "Übernehmen" })).toBeInViewport();
  });

  // Task: TASK-0302 AC-03
  test("a confirmation fits at 200 % zoom", async ({ page }) => {
    await page.setViewportSize({ width: 640, height: 400 });
    await page.goto(`${ADMIN_LOBBY}?mock=servers`);
    await page.evaluate(() => {
      document.documentElement.style.zoom = "2";
    });
    await page.getByRole("button", { name: "Neu installieren", exact: true }).click();
    const dialog = page.getByRole("alertdialog");
    await expect(dialog).toBeVisible();
    await expectNoHorizontalScroll(page);
    await expect(dialog.getByRole("button", { name: "Abbrechen" })).toBeInViewport();
  });

  // Task: TASK-0608 AC-03
  for (const { name, text, open } of [...longestTexts, ...longerLabels]) {
    test(`long German texts: ${name}`, async ({ page }) => {
      await open(page);
      const shown = page.getByText(text).filter({ visible: true }).first();
      for (const viewport of [
        { width: 320, height: 640 },
        { width: 640, height: 400 },
      ]) {
        await page.setViewportSize(viewport);
        await expect(shown).toBeVisible();
        await waitForAnimations(page);
        // Inside a dialog only what is scrolled into view can lie on other text.
        await shown.scrollIntoViewIfNeeded();
        await expectNoHorizontalScroll(page);
        await expectNoLayoutFaults(page);
      }
    });
  }

  // Task: TASK-0608 AC-03
  test("the check for long texts finds each kind of fault", async ({ page }) => {
    await page.setContent(`
      <body style="font: 16px/20px sans-serif; hyphens: auto; overflow-wrap: anywhere">
        <p style="width: 80px; overflow: hidden; white-space: nowrap">Wird heruntergeladen</p>
        <p style="width: 80px; white-space: nowrap">Berechtigungen im Einzelnen</p>
        <p style="margin: 0">Speichern</p>
        <p style="margin: -20px 0 0">Abbrechen</p>
        <p style="width: 80px">moderatorin@beispiel.example</p>
        <p style="width: 80px; hyphens: manual">administratorin@beispiel.example</p>
        <p translate="no" style="width: 80px; overflow: hidden; white-space: nowrap; text-overflow: ellipsis">survival.beispiel.example</p>
      </body>`);
    const faults = await layoutFaults(page);
    expect(faults.cut).toEqual(["Wird heruntergeladen"]);
    expect(faults.spilled).toEqual(["Berechtigungen im Einzelnen"]);
    expect(faults.overlapping).toEqual(["Speichern × Abbrechen"]);
    expect(faults.hyphenated.map((address) => address.replaceAll("|", ""))).toContain(
      "moderatorin@beispiel.example",
    );
    expect(faults.hyphenated.join()).not.toContain("administratorin");
  });
});

test.describe("pseudo-locale en-XA", () => {
  test.use({ viewport: { width: 1280, height: 800 }, locale: "en-XA" });

  // Task: TASK-0302 AC-02
  test("40 % longer texts in a long dialog are not cut", async ({ page }) => {
    await page.goto(`${ADMIN_LOBBY}?tab=startup&mock=servers`);
    await page.getByRole("button", { name: pseudoPattern("Edit resources") }).click();
    const dialog = page.getByRole("dialog");
    await expect(dialog).toBeVisible();
    await expectNoHorizontalScroll(page);
    await expectNoTruncation(page);
  });
});
