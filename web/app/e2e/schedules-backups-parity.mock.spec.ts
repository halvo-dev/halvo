// TASK-0589: delete-files tasks, export and import of schedules, deleting all
// backups, checksums and exports of a download, the backups of a transfer and
// its live log. The mock panel answers like today's; `mock-lifecycle=next`
// (src/mocks/schedules-backups-parity.ts) switches to one with the newer
// options, so both the refusal and the success are driven. Keyboard only, axe
// in light and dark, 320 CSS px, German.
import { readFile } from "node:fs/promises";
import { expect, type Locator, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { pressButton, recordCspViolations, unexpectedCspViolations } from "./helpers";

const LOBBY = "/servers/srv_01jd0000000000000000000001";
const ADMIN_LOBBY = "/admin/servers/srv_01jd0000000000000000000001";
const NODE_3 = "node_01jd0000000000000000000003";
/** The first page of a run also waits for the app's cold start. */
const COLD_START = { timeout: 15_000 };
const SHOTS = process.env.TASK_0589_SHOTS;

type Lifecycle = "today" | "next";

/** The state in light and dark: no axe finding, and the pictures of the review if asked for. */
async function check(page: Page, name: string, show?: Locator) {
  const size = page.viewportSize();
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme });
    await waitForAnimations(page);
    await expectNoAxeViolations(page);
    if (SHOTS === undefined) continue;
    for (const width of [1280, 390]) {
      await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
      await show?.scrollIntoViewIfNeeded();
      await waitForAnimations(page);
      await page.screenshot({ path: `${SHOTS}/${name}-${width}-${colorScheme}.png` });
    }
    if (size !== null) await page.setViewportSize(size);
  }
  await page.setViewportSize({ width: 320, height: 640 });
  await expectNoHorizontalScroll(page);
  if (size !== null) await page.setViewportSize(size);
}

async function menuAction(page: Page, menu: string, item: string) {
  await pressButton(page, menu);
  const menuItem = page.getByRole("menuitem", { name: item });
  await expect(menuItem).toBeVisible();
  await menuItem.focus();
  await page.keyboard.press("Enter");
}

async function openSchedules(page: Page, node: Lifecycle) {
  await page.goto(`${LOBBY}/schedules?mock=servers&mock-lifecycle=${node}`);
  await expect(page.getByRole("button", { name: "Details of Nightly restart" })).toBeVisible(
    COLD_START,
  );
}

async function openBackups(page: Page, node: Lifecycle) {
  await page.goto(`${LOBBY}/backups?mock=servers&mock-lifecycle=${node}`);
  await expect(page.getByRole("button", { name: "More actions for all backups" })).toBeVisible(
    COLD_START,
  );
}

/** The create sheet with one delete-files task. */
async function openCleanup(page: Page) {
  await pressButton(page, "Create schedule");
  const sheet = page.getByRole("dialog");
  // The sheet starts in the name field; keys pressed before that are lost.
  await expect(sheet.getByLabel("Name")).toBeFocused();
  await page.keyboard.type("Cleanup");
  await pressButton(page, "Add task");
  await sheet.getByLabel("Action").selectOption({ label: "Delete files" });
  return { sheet, paths: sheet.getByLabel("Files and folders to delete") };
}

const file = (name: string, content: string) => ({
  name,
  mimeType: "application/json",
  buffer: Buffer.from(content),
});

const FOREIGN = {
  format: "halvo.schedule.v1",
  schedule: {
    name: "Wöchentliche Aufräumaktion für die Bauwelten <b>mit</b> einem sehr langen Namen",
    cron: "61 4 * * *",
    timezone: "Europe/Berlin",
    active: true,
    only_when_online: false,
    webhook: "https://example.com",
    tasks: [
      {
        sequence: 1,
        action: "command",
        payload: { command: "say <img src=x onerror=alert(1)>" },
        offset_seconds: 0,
        continue_on_failure: false,
      },
      { sequence: 2, action: "delete_files", payload: { delete_files: ["../other"] } },
      {
        sequence: 3,
        action: "backup",
        payload: { backup: { ignored: ["*", "cache/\u202egnp.exe", "logs/ "] } },
      },
    ],
  },
};

// Task: TASK-0589 AC-01
test("a delete-files task: paths are checked, a node of today refuses it", async ({ page }) => {
  const violations = await recordCspViolations(page);
  await openSchedules(page, "today");
  const { sheet, paths } = await openCleanup(page);
  await paths.fill("logs/old.log\n../other-server");
  const save = sheet.getByRole("button", { name: "Create schedule" });
  await save.press("Enter");
  await expect(paths).toBeFocused();
  await expect(paths).toHaveAccessibleDescription(/Path 2: “\.”, “\.\.”/);
  await check(page, "schedule-delete-files-invalid", paths);

  await paths.fill("logs/old.log\nworld_nether");
  await save.press("Enter");
  await expect(
    sheet.getByText(
      "This server's node cannot delete files for a schedule yet. Nothing was saved.",
    ),
  ).toBeVisible();
  await check(page, "schedule-delete-files-refused", sheet.getByLabel("Action"));
  expect(unexpectedCspViolations(await violations())).toEqual([]);
});

// Task: TASK-0589 AC-01
test("a delete-files task is saved, and only a run on its own names its paths", async ({
  page,
}) => {
  await openSchedules(page, "next");
  const { sheet, paths } = await openCleanup(page);
  await paths.fill("logs/old.log\nworld_nether");
  await sheet.getByRole("button", { name: "Create schedule" }).press("Enter");
  await expect(sheet).toBeHidden();
  await pressButton(page, "Run now: Cleanup");
  // The start opens the details with the run history.
  const manual = page.getByRole("list", { name: "Runs of Cleanup" });
  await expect(manual.locator("[data-step-state=succeeded]")).toHaveCount(1, { timeout: 30_000 });
  await expect(manual.locator("[data-path]")).toHaveCount(0);

  await pressButton(page, "Details of World cleanup");
  const runs = page.getByRole("list", { name: "Runs of World cleanup" });
  await expect(runs.locator("[data-path]")).toHaveText([
    "logs/old.logDeleted or no longer there",
    "world_netherDeleted or no longer there",
    "cache/⟨U+202E⟩gnp.exeUnknown: it may still be there",
  ]);
  await check(page, "schedule-paths-outcome", runs);
});

// Task: TASK-0589 AC-02
test("an exported schedule can be read, changed and imported again", async ({ page }) => {
  await openSchedules(page, "today");
  const download = page.waitForEvent("download");
  await menuAction(page, "More actions for Nightly restart", "Export");
  const saved = await download;
  expect(saved.suggestedFilename()).toMatch(/\.json$/);
  const exported = await readFile(await saved.path(), "utf8");

  await pressButton(page, "Import");
  const sheet = page.getByRole("dialog", { name: "Import a schedule" });
  const input = sheet.getByLabel("Schedule file");
  await expect(input).toBeFocused();
  await input.setInputFiles(file("nightly.json", exported));
  await expect(sheet.getByText("The preview is ready. No problems found.")).toBeAttached();
  await expect(sheet.getByText("say Neustart in 5 Minuten")).toBeVisible();
  await check(page, "schedule-import-preview");
  // Nothing is saved before the confirmation.
  await expect(page.locator("[data-schedule]")).toHaveCount(4);
  await sheet.getByRole("button", { name: "Import schedule" }).press("Enter");
  await expect(sheet).toBeHidden();
  await expect(page.locator("[data-schedule]")).toHaveCount(5);
});

// Task: TASK-0589 AC-02
test("a file with problems names each place and saves nothing", async ({ page }) => {
  const violations = await recordCspViolations(page);
  await openSchedules(page, "today");
  await pressButton(page, "Import");
  const sheet = page.getByRole("dialog", { name: "Import a schedule" });
  const input = sheet.getByLabel("Schedule file");
  await expect(input).toBeFocused();
  await input.setInputFiles(file("big.json", " ".repeat(256 * 1024 + 1)));
  await expect(input).toHaveAccessibleDescription(/larger than/);
  await input.setInputFiles(file("broken.json", JSON.stringify(FOREIGN)));
  await expect(sheet.getByText(/is not a setting of a schedule/)).toBeVisible();
  // A problem of a task stands at the task.
  await expect(sheet.getByText(/Path 1: “\.”, “\.\.”/)).toBeVisible();
  // The panel's verdict on the expression counts before anything is saved.
  await expect(sheet.getByText(/This expression is not valid or never matches/)).toBeVisible();
  // Every pattern of the ignore list is there, also what would be invisible.
  const ignored = sheet.getByRole("list", { name: "Ignore list of this task" });
  await expect(ignored.getByRole("listitem")).toHaveText([
    "*",
    "cache/⟨U+202E⟩gnp.exe",
    "logs/⟨U+0020⟩",
  ]);
  // Markup of the file is text.
  await expect(sheet.getByText("say <img src=x onerror=alert(1)>")).toBeVisible();
  await expect(sheet.locator("img")).toHaveCount(0);
  await check(page, "schedule-import-problems", ignored);
  await sheet.getByRole("button", { name: "Import schedule" }).press("Enter");
  await expect(sheet).toBeVisible();
  await expect(page.locator("[data-schedule]")).toHaveCount(4);
  expect(unexpectedCspViolations(await violations())).toEqual([]);
});

// Task: TASK-0589 AC-03
test("delete all backups: named blockers first, then the deletion is confirmed", async ({
  page,
}) => {
  await openBackups(page, "next");
  await menuAction(page, "More actions for all backups", "Delete all backups");
  const dialog = page.getByRole("alertdialog", { name: "Delete all backups of Lobby?" });
  await expect(dialog.getByText(/removed from the backup storage: 8 at the moment/)).toBeVisible();
  const blockers = dialog.locator("[data-delete-blockers]");
  await expect(blockers).toContainText("Locked release (locked: unlock it first)");
  const confirm = dialog.getByRole("button", { name: "Delete all backups" });
  await expect(confirm).toBeDisabled();
  await check(page, "backups-delete-all-blocked");
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();
  await expect(page.getByRole("button", { name: "More actions for all backups" })).toBeFocused();

  await menuAction(page, "More actions for Locked release", "Rename or lock");
  const edit = page.getByRole("dialog", { name: "Edit Locked release" });
  await expect(edit.getByLabel("Name")).toBeFocused();
  await edit.getByRole("checkbox", { name: /Lock/ }).focus();
  await page.keyboard.press("Space");
  await page.keyboard.press("Enter");
  await expect(edit).toBeHidden();
  await menuAction(page, "More actions for all backups", "Delete all backups");
  // The running ones finish while the dialog is open.
  await expect(blockers).toHaveCount(0, { timeout: 30_000 });
  await expect(confirm).toBeEnabled();
  await check(page, "backups-delete-all");
  await confirm.press("Enter");
  await expect(dialog).toBeHidden();
  await expect(page.getByText("The deletion of all backups has started.")).toBeAttached();
  await expect(page.getByRole("heading", { name: "Backups", level: 2 })).toBeFocused();
});

// AC: SPEC-0006 AC-73
test("checksums say what to compare them with", async ({ page }) => {
  await openBackups(page, "today");
  await pressButton(page, "Details of Before the 1.21 update");
  const heading = page.getByText("Checksum of the saved content");
  await expect(heading).toBeVisible();
  await expect(page.getByText(/It does not match the downloaded file/)).toBeVisible();
  await expect(
    page.getByText(/Not available: this version does not compute a checksum/),
  ).toBeVisible();
  await check(page, "backup-checksums", heading);
});

test("a download today: waiting can be ended, the node goes on", async ({ page }) => {
  await openBackups(page, "today");
  await menuAction(page, "More actions for Before the 1.21 update", "Download");
  await pressButton(page, "Cancel the preparation of Before the 1.21 update");
  await expect(page.getByText(/This panel cannot stop the node yet/)).toBeVisible();
});

// AC: SPEC-0006 AC-73
test("an export: progress, cancel, then size, resume and checksum of the file", async ({
  page,
}) => {
  await openBackups(page, "next");
  await menuAction(page, "More actions for Before the 1.21 update", "Download");
  const progress = page.locator("[data-download-progress]");
  await expect(progress).toBeVisible();
  await pressButton(page, "Cancel the preparation of Before the 1.21 update");
  await expect(page.getByText("The preparation was canceled.")).toBeVisible();

  await menuAction(page, "More actions for Before the 1.21 update", "Download");
  const save = page.getByRole("button", { name: "Save the file of Before the 1.21 update" });
  await expect(save).toBeVisible({ timeout: 30_000 });
  await expect(page.locator("[data-download-resumable=true]")).toContainText("700 MiB");
  await expect(page.getByText(/must print the same value/)).toBeVisible();
  await check(page, "backup-download-ready", save);
});

async function openTransferDialog(page: Page, node: Lifecycle) {
  await page.goto(`${ADMIN_LOBBY}?tab=lifecycle&mock=transfers&mock-lifecycle=${node}`);
  await pressButton(page, "Move to another node");
  const dialog = page.getByRole("dialog", { name: "Move Lobby to another node" });
  await expect(dialog).toBeVisible();
  await dialog.getByRole("combobox", { name: "Target node" }).selectOption(NODE_3);
  const along = dialog.getByRole("checkbox", { name: "Move the node-local backups along" });
  await along.focus();
  await page.keyboard.press("Space");
  await expect(along).toBeChecked();
  return dialog;
}

// AC: SPEC-0011 AC-12
test("a selection of backups is refused by the panel of today, nothing starts", async ({
  page,
}) => {
  const dialog = await openTransferDialog(page, "today");
  await expect(dialog.getByRole("checkbox", { name: /Locked release/ })).toBeDisabled();
  await dialog.getByRole("checkbox", { name: /With unreadable files/ }).focus();
  await page.keyboard.press("Space");
  const warning = dialog.locator("[data-warning=backups-left-out]");
  await expect(warning).toContainText("1 backup will be deleted");
  await check(page, "transfer-backups", warning);
  await dialog.getByRole("button", { name: "Start transfer" }).press("Enter");
  const refusal = dialog.getByText(
    "This panel cannot move a selection of the backups yet. Select all of them or none. Nothing was started.",
  );
  await expect(refusal).toBeVisible();
  await check(page, "transfer-backups-refused", refusal);
});

// Task: TASK-0589 AC-04
test("the transfer log follows, stops when scrolled up and returns by button", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  const violations = await recordCspViolations(page);
  const dialog = await openTransferDialog(page, "next");
  await dialog.getByRole("button", { name: "Start transfer" }).press("Enter");
  await expect(dialog).toBeHidden();
  const log = page.locator("[data-transfer-log]");
  const rows = log.locator(".xterm-rows");
  await expect(rows).toContainText("copied");
  await check(page, "transfer-log", log);

  // Small windows, so the lines need scrolling; each size wraps them anew.
  for (const [width, height] of [
    [700, 300],
    [330, 640],
    [390, 300],
  ] as const) {
    await page.setViewportSize({ width, height });
  }
  await expect(page.locator('[data-transfer-state="done"]')).toBeVisible({ timeout: 45_000 });
  await log.scrollIntoViewIfNeeded();
  await expect(rows).toContainText("Done");
  // Nobody has scrolled: a changed window size does not end the following.
  const back = log.locator("[data-new-lines]");
  await expect(back).toHaveCount(0);
  await log.locator(".xterm").hover();
  await page.mouse.wheel(0, -400);
  await expect(back).toHaveText("To the end");
  await expect(rows).not.toContainText("Done");
  await back.press("Enter");
  await expect(back).toHaveCount(0);
  await expect(rows).toContainText("Done");
  expect(unexpectedCspViolations(await violations())).toEqual([]);
});

test.describe("320 CSS px with long German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  // AC: SPEC-0006 AC-73
  // AC: SPEC-0011 AC-12
  test("the new views fit and address the reader as Sie", async ({ page }) => {
    const seen: string[] = [];
    const look = async (view: Locator) => {
      await waitForAnimations(page);
      await expectNoHorizontalScroll(page);
      const box = await view.boundingBox();
      expect(box?.width ?? 0).toBeLessThanOrEqual(320);
      seen.push((await view.textContent()) ?? "");
    };
    await page.goto(`${LOBBY}/schedules?mock=servers&mock-lifecycle=today`);
    await pressButton(page, "Importieren");
    const sheet = page.getByRole("dialog", { name: "Zeitplan importieren" });
    await expect(sheet.getByLabel("Zeitplandatei")).toBeFocused();
    await sheet
      .getByLabel("Zeitplandatei")
      .setInputFiles(file("aufraeumen.json", JSON.stringify(FOREIGN)));
    await expect(sheet.getByText(/ist keine Einstellung eines Zeitplans/)).toBeVisible();
    await look(sheet);

    await page.goto(`${LOBBY}/backups?mock=servers&mock-lifecycle=today`);
    await pressButton(page, "Details zu Before the 1.21 update");
    await expect(page.getByText("Prüfsumme des gesicherten Inhalts")).toBeVisible();
    await look(page.locator("main"));
    await menuAction(page, "Weitere Aktionen für alle Backups", "Alle Backups löschen");
    const confirm = page.getByRole("alertdialog");
    await expect(confirm.locator("[data-delete-blockers]")).toBeVisible();
    await look(confirm);

    await page.goto(`${LOBBY}/backups?mock=servers&mock-lifecycle=next`);
    await menuAction(page, "Weitere Aktionen für Before the 1.21 update", "Herunterladen");
    await expect(page.locator("[data-download-progress]")).toBeVisible();
    await look(page.locator("main"));
    await expect(page.locator("[data-download-resumable=true]")).toBeVisible({ timeout: 30_000 });
    await look(page.locator("main"));

    await page.goto(`${ADMIN_LOBBY}?tab=lifecycle&mock=transfers&mock-lifecycle=today`);
    await pressButton(page, "Auf anderen Knoten verschieben");
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("checkbox", { name: "Backups auf dem Knoten mitnehmen" }).check();
    await dialog.getByRole("checkbox", { name: /With unreadable files/ }).uncheck();
    await expect(dialog.locator("[data-warning=backups-left-out]")).toBeVisible();
    await look(dialog);
    expect(seen.join(" ")).not.toMatch(/\b(du|dein|deine|dich|dir)\b/i);
  });
});
