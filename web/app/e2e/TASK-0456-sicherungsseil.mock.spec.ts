import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";

// TASK-0456 "Sicherungsseil" (SPEC-0015 D38/D39, W6): the restore dialog with
// the backup as a waymark, the preselected safety rope, "what changes" from
// the node's comparison, the two steps while it runs and the way back after.
// German UI (formal Sie). The mock (`servers`) has Lobby with six counted
// backups of ten; the `rope-*` scenarios hold the other states of the mockup.

test.use({ locale: "de-DE", trace: "off", video: "off" });

const BACKUPS = "/servers/srv_01jd0000000000000000000001/backups";
const TARGET = "Before the 1.21 update";
/** A pre-backup and a restore move one step per list read (every 2 s). */
const FLOW_TIMEOUT = 45_000;
const shots = process.env.HALVO_TASK0456_SHOTS;

test.beforeEach(() => {
  test.setTimeout(120_000);
});

async function shot(page: Page, name: string) {
  if (shots === undefined) return;
  mkdirSync(shots, { recursive: true });
  await page.screenshot({ path: join(shots, `${name}.png`), fullPage: false });
}

async function open(page: Page, scenario = "servers", width = 1440) {
  await page.setViewportSize({ width, height: width < 600 ? 844 : 1000 });
  await page.goto(`${BACKUPS}?mock=${scenario}`);
  await expect(page.getByRole("table", { name: "Backups von Lobby" })).toBeVisible({
    timeout: 30_000,
  });
}

function trigger(page: Page, name = TARGET) {
  return page.getByRole("button", { name: `${name} wiederherstellen`, exact: true });
}

async function openDialog(page: Page) {
  await trigger(page).click();
  const dialog = page.getByRole("dialog", { name: "Dieses Backup wiederherstellen?" });
  await expect(dialog).toBeVisible();
  return dialog;
}

async function showChanges(page: Page) {
  const dialog = page.getByRole("dialog");
  await dialog.getByText("Was sich ändert", { exact: true }).click();
  return dialog;
}

for (const scheme of ["dark", "light"] as const) {
  for (const width of [1440, 390, 320]) {
    // Task: TASK-0456 AC-01
    // Task: TASK-0456 AC-03
    test(`dialog with waymark, rope and what changes (${scheme}, ${width} px)`, async ({
      page,
    }) => {
      await page.emulateMedia({ colorScheme: scheme });
      await open(page, "servers", width);
      const dialog = await openDialog(page);
      const route = dialog.getByRole("list", { name: "Von jetzt zurück zur Wegmarke" });
      await expect(route.getByRole("heading", { name: "Jetzt" })).toBeVisible();
      await expect(route.getByRole("heading", { name: TARGET })).toBeVisible();
      await expect(route).toContainText("1 GiB");
      const rope = dialog.getByLabel("Vorher aktuellen Stand sichern");
      await expect(rope).toBeChecked();
      await expect(rope).toHaveAccessibleDescription(/Danach sind 7 von 10 Backups belegt\./);
      await expect(
        dialog.getByRole("button", { name: "Sichern und Dateien zusammenführen" }),
      ).toBeVisible();
      await showChanges(page);
      const list = dialog.getByRole("list", { name: "Änderungen nach Ordner und Plugin" });
      await expect(list).toBeVisible({ timeout: 15_000 });
      await expect(list.getByRole("listitem").first()).toContainText("world/");
      await expect(list).toContainText("EssentialsX.jar");
      await expectNoHorizontalScroll(page);
      await expectNoAxeViolations(page);
      await shot(page, `dialog-${scheme}-${width}`);
    });
  }
}

// Task: TASK-0456 AC-01
// Task: TASK-0456 AC-03
test("keyboard: rope, what changes, restore, steps and the way back", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await open(page);
  const restore = trigger(page);
  await restore.focus();
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("dialog", { name: "Dieses Backup wiederherstellen?" });
  // The first field takes focus: how the files are restored.
  await expect(dialog.getByLabel("Zusammenführen", { exact: true })).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(dialog.getByLabel("Ersetzen", { exact: true })).toBeChecked();
  await page.keyboard.press("Tab");
  await expect(
    dialog.getByLabel("Mir ist klar, dass alle aktuellen Dateien ersetzt werden."),
  ).toBeFocused();
  await page.keyboard.press("Space");
  await page.keyboard.press("Tab");
  const rope = dialog.getByLabel("Vorher aktuellen Stand sichern");
  await expect(rope).toBeFocused();
  // Without the rope the action turns into the destructive plain restore, and back.
  await page.keyboard.press("Space");
  await expect(
    dialog.getByRole("button", { name: "Ohne Sicherung alle Dateien ersetzen" }),
  ).toBeVisible();
  await page.keyboard.press("Space");
  await expect(rope).toBeChecked();
  // Changing the rope asks for the replace confirmation again (review B1).
  const confirm = dialog.getByLabel("Mir ist klar, dass alle aktuellen Dateien ersetzt werden.");
  await expect(confirm).not.toBeChecked();
  await page.keyboard.press("Shift+Tab");
  await expect(confirm).toBeFocused();
  await page.keyboard.press("Space");
  await page.keyboard.press("Tab");
  await expect(rope).toBeFocused();
  await page.keyboard.press("Tab");
  const summary = dialog.getByText("Was sich ändert", { exact: true });
  await expect(summary).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(dialog.getByRole("list", { name: "Änderungen nach Ordner und Plugin" })).toBeVisible(
    {
      timeout: 15_000,
    },
  );
  await expect(dialog).toContainText("werden entfernt");
  await shot(page, "dialog-replace-changes");
  const submit = dialog.getByRole("button", { name: "Sichern und alle Dateien ersetzen" });
  await submit.focus();
  await page.keyboard.press("Enter");
  await expect(dialog).toBeHidden();
  // The trigger is disabled while the server restores: focus lands on the status line.
  await expect(restore).toBeDisabled();
  const status = page.locator("[data-restore-status]");
  await expect(status).toContainText("Der aktuelle Stand wird gesichert");
  await expect(status).toBeFocused();
  // The restore banner shows both steps: the pre-backup first, then the restore.
  const steps = page.locator("[data-slot=safety-steps]");
  await expect(steps).toContainText("Aktueller Stand wird gesichert");
  await shot(page, "steps-backing-up");
  // The pre-backup carries the tag in the list.
  await expect(page.locator("[data-badge=pre-restore]").first()).toHaveText(
    "Vor Wiederherstellung",
  );
  await expect(steps).toContainText("Aktuellen Stand gesichert", { timeout: FLOW_TIMEOUT });
  await shot(page, "steps-restoring");
  const notice = page.locator("[data-notice=safety-restored]");
  await expect(notice).toBeVisible({ timeout: FLOW_TIMEOUT });
  await expect(notice).toContainText(/Lobby hat wieder den Stand vom/);
  await waitForAnimations(page);
  await shot(page, "after-way-back");
  await expectNoAxeViolations(page);
  const back = notice.getByRole("button", { name: /^Zurück zum Stand von / });
  await back.focus();
  await page.keyboard.press("Enter");
  const way = page.getByRole("dialog", { name: "Dieses Backup wiederherstellen?" });
  await expect(way).toBeVisible();
  await expect(way.getByRole("list", { name: "Von jetzt zurück zur Wegmarke" })).toContainText(
    "Before restore",
  );
  await page.keyboard.press("Escape");
  await expect(back).toBeFocused();
});

// Task: TASK-0456 AC-03
test("reduced motion: no running step mark, no chevron transition", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "light", reducedMotion: "reduce" });
  await open(page);
  const dialog = await openDialog(page);
  const chevron = dialog.locator("[data-slot=comparison] summary svg");
  // The app's reduced-motion rule shortens every transition to (almost) nothing.
  const duration = await chevron.evaluate((element) =>
    Number.parseFloat(getComputedStyle(element).transitionDuration),
  );
  expect(duration).toBeLessThan(0.01);
  await dialog.getByRole("button", { name: "Sichern und Dateien zusammenführen" }).click();
  const steps = page.locator("[data-slot=safety-steps]");
  await expect(steps).toBeVisible();
  const spinning = await page.evaluate(
    () =>
      document
        .getAnimations()
        .filter((animation) => (animation as CSSAnimation).animationName === "spin").length,
  );
  expect(spinning).toBe(0);
});

// Task: TASK-0456 AC-02
test("every backup used: the rope shows the way to free a slot", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await open(page, "rope-full");
  const dialog = await openDialog(page);
  const rope = dialog.getByLabel("Vorher aktuellen Stand sichern");
  await expect(rope).toBeDisabled();
  await expect(rope).not.toBeChecked();
  await expect(rope).toHaveAccessibleDescription(/Alle 6 Backups sind belegt\./);
  await expect(dialog.getByRole("button", { name: "Ohne Sicherung zusammenführen" })).toBeVisible();
  // The comparison of a very large tree is bounded.
  await showChanges(page);
  await expect(dialog.getByText(/Der Vergleich wurde vorzeitig beendet/)).toBeVisible({
    timeout: 15_000,
  });
  await expectNoAxeViolations(page);
  await shot(page, "rope-full");
  const manage = dialog.getByRole("button", { name: "Backups verwalten" });
  await manage.focus();
  await page.keyboard.press("Enter");
  await expect(dialog).toBeHidden();
  await expect(trigger(page)).toBeFocused();
});

// Task: TASK-0456 AC-02
test("without create permission the rope is unavailable with the reason", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "light" });
  await open(page, "rope-restore-only");
  const dialog = await openDialog(page);
  const rope = dialog.getByLabel("Vorher aktuellen Stand sichern");
  await expect(rope).toBeDisabled();
  await expect(rope).toHaveAccessibleDescription(
    /Sie dürfen für diesen Server keine Backups erstellen\./,
  );
  await expectNoAxeViolations(page);
  await shot(page, "rope-no-permission");
});

// Task: TASK-0456 AC-01b
test("a node too old for the comparison: calm hint, the restore still works", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await open(page, "rope-old-node");
  const dialog = await openDialog(page);
  await showChanges(page);
  await expect(dialog.getByText(/Dieser Knoten kann den Vergleich noch nicht\./)).toBeVisible({
    timeout: 15_000,
  });
  await expect(dialog.getByRole("alert")).toHaveCount(0);
  await expectNoAxeViolations(page);
  await shot(page, "compare-unavailable");
  await dialog.getByRole("button", { name: "Sichern und Dateien zusammenführen" }).click();
  await expect(dialog).toBeHidden();
  await expect(page.locator("[data-slot=safety-steps]")).toBeVisible();
});

// Task: TASK-0456 AC-01
test("a failed comparison says so and offers to compare again", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "light" });
  await open(page, "rope-compare-failed");
  const dialog = await openDialog(page);
  await showChanges(page);
  await expect(dialog.getByText(/Der Vergleich ist fehlgeschlagen\./)).toBeVisible({
    timeout: 15_000,
  });
  await expect(dialog.getByRole("button", { name: "Erneut vergleichen" })).toBeVisible();
  await expectNoAxeViolations(page);
  await shot(page, "compare-failed");
});

// Task: TASK-0456 AC-01
for (const scheme of ["dark", "light"] as const) {
  test(`after a safety restore: way back and why nothing was restored (${scheme})`, async ({
    page,
  }) => {
    await page.emulateMedia({ colorScheme: scheme });
    await open(page, "rope-restored", 390);
    await expect(page.locator("[data-notice=safety-restored]")).toBeVisible();
    await expectNoHorizontalScroll(page);
    await expectNoAxeViolations(page);
    await shot(page, `after-${scheme}-390`);
    await open(page, "rope-not-restored");
    const notice = page.locator("[data-notice=safety-not-restored]");
    await expect(notice).toContainText("Es wurde nichts wiederhergestellt");
    await expect(notice).toContainText("Die Dateien des Servers sind unverändert.");
    await expectNoAxeViolations(page);
    await shot(page, `not-restored-${scheme}`);
  });
}

// Task: TASK-0456 AC-03
// Review B3 of c1ddbfce: at 320 px with a 170-character backup name, Tab and
// Shift+Tab stay inside the dialog and no focused control sits under the
// sticky title.
test("320 px with a long backup name: focus stays inside and in view", async ({ page }) => {
  const longName = "Überlebensweltsicherungsverzeichnis".repeat(7).slice(0, 170);
  await page.addInitScript(
    ({ target, longName }) => {
      const original = window.fetch.bind(window);
      window.fetch = async (input, init) => {
        const response = await original(input, init);
        const url = new URL(input instanceof Request ? input.url : String(input), location.href);
        const method = init?.method ?? (input instanceof Request ? input.method : "GET");
        if (method !== "GET" || !response.ok || !url.pathname.endsWith("/backups")) return response;
        const body = await response.json();
        for (const backup of body.data ?? []) {
          if (backup.name === target) backup.name = longName;
        }
        return Response.json(body, { status: response.status });
      };
    },
    { target: TARGET, longName },
  );
  await page.emulateMedia({ colorScheme: "light" });
  await open(page, "servers", 320);
  const restore = trigger(page, longName);
  await restore.focus();
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("dialog", { name: "Dieses Backup wiederherstellen?" });
  await expect(dialog.getByLabel("Zusammenführen", { exact: true })).toBeFocused();
  await waitForAnimations(page);
  const focusState = () =>
    page.evaluate(() => {
      const active = document.activeElement as HTMLElement | null;
      if (active === null) return { inside: false, visible: false, name: "none" };
      // A focus guard is outside the dialog: a fast next Tab leaves from it.
      if (active.hasAttribute("data-base-ui-focus-guard")) {
        return { inside: false, visible: false, name: "guard" };
      }
      const box = active.getBoundingClientRect();
      const top = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
      return {
        inside: active.closest("[role=dialog]") !== null,
        visible: top !== null && (active === top || active.contains(top) || top.contains(active)),
        name: `${active.tagName} ${active.getAttribute("type") ?? ""} ${active.textContent?.slice(0, 30) ?? ""}`,
      };
    });
  const states = [];
  // Consecutive presses without a pause, like a held Tab key.
  for (let i = 0; i < 10; i++) {
    await page.keyboard.press("Tab");
    states.push(await focusState());
  }
  for (let i = 0; i < 10; i++) {
    await page.keyboard.press("Shift+Tab");
    states.push(await focusState());
  }
  expect(states.filter((state) => !state.inside)).toEqual([]);
  expect(states.filter((state) => !state.visible)).toEqual([]);
  await expectNoHorizontalScroll(page);
  await page.keyboard.press("Escape");
  await expect(restore).toBeFocused();
});

// Task: TASK-0456 AC-03
// Review B4 of c1ddbfce: starting the way back keeps focus on the status line.
test("the way back: starting it moves focus to the status line", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await open(page, "rope-restored");
  const back = page.getByRole("button", { name: /^Zurück zum Stand von / });
  await back.focus();
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("dialog", { name: "Dieses Backup wiederherstellen?" });
  const submit = dialog.getByRole("button", { name: "Sichern und Dateien zusammenführen" });
  await submit.focus();
  await page.keyboard.press("Enter");
  await expect(page.locator("[data-slot=safety-steps]")).toBeVisible();
  await expect(back).toHaveCount(0);
  const status = page.locator("[data-restore-status]");
  await expect(status).toBeFocused();
  await expect(status).toContainText("Der aktuelle Stand wird gesichert");
});
