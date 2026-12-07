// SPEC-0006 AC-28 and AC-30 (W part), TASK-0058 AC-1, AC-3, AC-4, T-B07: the
// server backups page.
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type {
  BackupDownloadGrant,
  BackupTarget,
  RecoveryStatus,
} from "@/features/backups/backup-model";
import type { Backup, Server } from "@/lib/api";
import {
  backupStates,
  makeBackup,
  makeBackupTarget,
  makeGrant,
  makeRecoveryStatus,
} from "@/mocks/backup-fixtures";
import { makeServer, makeUser } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";
const PAGE = `/servers/${SERVER_ID}/backups`;
const ALL = [
  "server.details.read",
  "server.backups.read",
  "server.backups.create",
  "server.backups.delete",
  "server.backups.download",
  "server.backups.restore",
];

function serve({
  backups = backupStates(),
  server = {},
  targets = [makeBackupTarget()],
  recovery = makeRecoveryStatus(),
}: {
  backups?: Backup[];
  server?: Partial<Server>;
  targets?: BackupTarget[];
  recovery?: RecoveryStatus;
} = {}) {
  network.use(
    onGet("/api/client/servers/{server_id}", () =>
      json(makeServer({ backup_limit: 10, effective_permissions: ALL, ...server })),
    ),
    onGet("/api/client/servers/{server_id}/backups", () => json({ data: backups })),
    onGet("/api/application/backup-targets", () => json({ data: targets })),
    onGet("/api/application/recovery", () => json(recovery)),
  );
}

const player = makeUser({
  id: "usr_01jd0000000000000000000002",
  username: "player",
  root_admin: false,
});

afterEach(() => {
  vi.restoreAllMocks();
});

/** TASK-0306: one table row per backup; the details sit in the row's expansion. */
async function backupRows(name = "Backups of Lobby") {
  const table = await screen.findByRole("table", { name });
  return [...table.querySelectorAll<HTMLElement>("tbody tr[data-backup]")];
}

/** Opens the expansion of a row and returns it. */
async function expand(user: { click: (element: Element) => Promise<void> }, row: HTMLElement) {
  const name = row.querySelector("[data-backup-name]")?.textContent ?? "";
  const toggle = within(row).getByRole("button", { name: `Details of ${name}` });
  await user.click(toggle);
  expect(toggle).toHaveAttribute("aria-expanded", "true");
  const details = document.getElementById(toggle.getAttribute("aria-controls") ?? "");
  expect(details).not.toBeNull();
  expect(details).toBeVisible();
  return details as HTMLElement;
}

/** TASK-0303: rename, lock and delete sit in each backup's row menu (TASK-0306: download too). */
async function openRowMenu(user: { click: (element: Element) => Promise<void> }, name: string) {
  await user.click(await screen.findByRole("button", { name: `More actions for ${name}` }));
  return screen.findByRole("menu");
}

describe("/servers/$serverId/backups (AC-28)", () => {
  // AC: SPEC-0006 AC-28
  it("lists every state with progress, errors and explanations, names as text", async () => {
    signIn();
    serve();
    const { user } = renderApp(PAGE);
    const rows = await backupRows();
    expect(rows).toHaveLength(7);
    const running = rows[0] as HTMLElement;
    expect(within(running).getByText("Running")).toBeInTheDocument();
    expect(within(running).getByRole("progressbar", { name: /^Progress of/ })).toHaveAttribute(
      "value",
      "300",
    );
    expect(within(running).getByText("300 MiB of 1,000 MiB")).toBeInTheDocument();
    expect(within(rows[1] as HTMLElement).getByText("Waiting")).toBeInTheDocument();
    // TASK-0306: errors and warnings are marked in the row and explained in its expansion.
    const uncertain = rows[2] as HTMLElement;
    expect(within(uncertain).getByText("Result unknown")).toBeInTheDocument();
    expect(within(uncertain).getByText("Second attempt")).toBeInTheDocument();
    expect(within(uncertain).getByText("The details hold a warning.")).toBeInTheDocument();
    expect(uncertain).not.toHaveTextContent("The node has not reported the result yet.");
    expect(await expand(user, uncertain)).toHaveTextContent(
      "The node has not reported the result yet.",
    );
    const failed = rows[3] as HTMLElement;
    expect(within(failed).getByText("Failed")).toBeInTheDocument();
    expect(within(failed).getByText("The details say why it failed.")).toBeInTheDocument();
    expect(within(failed).getByText("Scheduled")).toBeInTheDocument();
    expect(await expand(user, failed)).toHaveTextContent(
      "The backup storage of this server is full.",
    );
    const incomplete = rows[4] as HTMLElement;
    const incompleteDetails = await expand(user, incomplete);
    expect(incompleteDetails).toHaveTextContent("3 files could not be read and are missing");
    // T-B07: patterns are text, never markup.
    expect(within(incompleteDetails).getByText("<b>not html</b>")).toBeInTheDocument();
    expect(incompleteDetails.querySelector("b")).toBeNull();
    expect(within(rows[5] as HTMLElement).getByText("Locked")).toBeInTheDocument();
    expect(screen.getByText("6 of 10 backups used")).toBeInTheDocument();
    // Only finished backups can be restored or downloaded.
    expect(within(running).queryByRole("button", { name: /^Restore/ })).toBeNull();
    expect(within(rows[6] as HTMLElement).getByRole("button", { name: /^Restore/ })).toBeEnabled();
    // TASK-0290 (audit §3.7): why an active backup cannot be deleted is said once, visibly.
    const notes = document.querySelectorAll("[data-notice=delete-active]");
    expect(
      [...notes].filter((note) => note.parentElement?.classList.contains("sr-only") !== true),
    ).toHaveLength(1);
    const runningName = running.querySelector("[data-backup-name]")?.textContent ?? "";
    const runningMenu = await openRowMenu(user, runningName);
    expect(within(runningMenu).queryByRole("menuitem", { name: "Download" })).toBeNull();
    const deleteRunning = within(runningMenu).getByRole("menuitem", { name: "Delete" });
    expect(deleteRunning).toHaveAttribute("aria-disabled", "true");
    expect(deleteRunning).toHaveAccessibleDescription(/cannot be deleted/);
  });

  // AC: SPEC-0006 AC-28
  it("shows the empty state, and backups turned off at limit 0", async () => {
    signIn();
    serve({ backups: [], server: { backup_limit: 0 } });
    renderApp(PAGE);
    // §3.10 (TASK-0298): one empty state says the feature is off, no second notice.
    expect(await screen.findByRole("heading", { name: "Backups are turned off" })).toBeVisible();
    expect(screen.getByText(/Backups are turned off for this server/)).toBeInTheDocument();
    expect(screen.queryByText("No backups yet")).toBeNull();
    expect(document.querySelector("[data-notice=backups-disabled]")).toBeNull();
    expect(screen.queryByRole("button", { name: "Create backup" })).toBeNull();
  });

  // AC: SPEC-0006 AC-28
  it("hides actions without permission and lock without the delete permission", async () => {
    signIn(player);
    serve({
      server: {
        access: "subuser",
        effective_permissions: [
          "server.details.read",
          "server.backups.read",
          "server.backups.create",
        ],
      },
    });
    const { user } = renderApp(PAGE);
    await backupRows();
    expect(screen.queryByRole("button", { name: /^Restore/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /^Download/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /^Delete/ })).toBeNull();
    // TASK-0306: download and delete live in the row menu; without them there is no menu.
    expect(screen.queryByRole("button", { name: /^More actions for/ })).toBeNull();
    // Not an admin: no admin notices and no admin requests (S-01: hidden only).
    expect(screen.queryByText(/No backup target is set up/)).toBeNull();
    await user.click(screen.getByRole("button", { name: "Create backup" }));
    const dialog = await screen.findByRole("dialog", { name: "Create a backup of Lobby" });
    expect(within(dialog).queryByLabelText("Lock the backup")).toBeNull();
  });

  // AC: SPEC-0006 AC-28
  it("says so without the read permission", async () => {
    signIn(player);
    serve({ server: { access: "subuser", effective_permissions: ["server.details.read"] } });
    renderApp(PAGE);
    expect(
      await screen.findByText("You do not have permission to see the backups of this server."),
    ).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Backups" })).toBeNull();
  });

  // AC: SPEC-0006 AC-28
  // AC: SPEC-0006 AC-30
  it("creates with name, ignore list and lock; Escape returns the focus", async () => {
    signIn();
    serve({ backups: [] });
    const sent: unknown[] = [];
    network.use(
      onPost("/api/client/servers/{server_id}/backups", async ({ request }) => {
        const body = await request.json();
        sent.push(body);
        return json(makeBackup({ name: body.name ?? "x", state: "pending" }), 202);
      }),
    );
    const { user } = renderApp(PAGE);
    const trigger = await screen.findByRole("button", { name: "Create backup" });
    await user.click(trigger);
    let dialog = await screen.findByRole("dialog", { name: "Create a backup of Lobby" });
    await user.keyboard("{Escape}");
    await waitFor(() => expect(trigger).toHaveFocus());
    await user.click(trigger);
    dialog = await screen.findByRole("dialog", { name: "Create a backup of Lobby" });
    await user.type(within(dialog).getByLabelText("Name (optional)"), "Vor dem Umbau");
    await user.type(
      within(dialog).getByLabelText("Files to leave out (optional)"),
      "logs/{Enter}{Enter}*.tmp",
    );
    await user.click(within(dialog).getByLabelText("Lock the backup"));
    await user.click(within(dialog).getByRole("button", { name: "Start backup" }));
    await waitFor(() =>
      expect(sent).toEqual([{ name: "Vor dem Umbau", ignored: ["logs/", "*.tmp"], locked: true }]),
    );
    expect(await screen.findByText("The backup “Vor dem Umbau” was started.")).toBeInTheDocument();
  });

  // AC: SPEC-0006 AC-28
  it("checks the ignore list before sending", async () => {
    signIn();
    serve({ backups: [] });
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Create backup" }));
    const dialog = await screen.findByRole("dialog");
    const field = within(dialog).getByLabelText("Files to leave out (optional)");
    await user.click(field);
    await user.paste(`ok\n${"x".repeat(513)}`);
    await user.click(within(dialog).getByRole("button", { name: "Start backup" }));
    expect(field).toHaveAttribute("aria-invalid", "true");
    expect(field).toHaveAccessibleDescription(/Line 2 is longer than 512 bytes\./);
    expect(field).toHaveFocus();
  });

  it.each([
    ["backup_limit_reached", {}, "The server has reached its backup limit."],
    ["rate_limited", { retryAfterSeconds: 420 }, "Too many requests. Try again in 7 minutes."],
    ["backup_target_unavailable", {}, "No backup target is available right now."],
    ["server_restoring", {}, "A backup is being restored."],
    ["storage_migration_required", {}, "The server's storage must be moved"],
  ] as const)("shows %s with its own message", async (code, options, text) => {
    signIn();
    serve({ backups: [] });
    network.use(onPost("/api/client/servers/{server_id}/backups", () => problem(code, options)));
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Create backup" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Start backup" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(text);
  });

  // AC: SPEC-0006 AC-28
  it("renames and locks, and blocks deleting a locked backup", async () => {
    signIn();
    const plain = makeBackup();
    const locked = makeBackup({
      id: "bkp_01jd0000000000000000000002",
      name: "Release",
      locked: true,
    });
    serve({ backups: [plain, locked] });
    const sent: unknown[] = [];
    network.use(
      onPatch("/api/client/servers/{server_id}/backups/{backup_id}", async ({ request }) => {
        sent.push(await request.json());
        return json({ ...plain, name: "Renamed", locked: true });
      }),
    );
    const { user } = renderApp(PAGE);
    const lockedMenu = await openRowMenu(user, "Release");
    const deleteLocked = within(lockedMenu).getByRole("menuitem", { name: "Delete" });
    expect(deleteLocked).toHaveAttribute("aria-disabled", "true");
    expect(deleteLocked).toHaveAccessibleDescription("Unlock it to delete it.");
    await user.keyboard("{Escape}");
    const plainMenu = await openRowMenu(user, "Before the 1.21 update");
    await user.click(within(plainMenu).getByRole("menuitem", { name: "Rename or lock" }));
    const dialog = await screen.findByRole("dialog", { name: "Edit Before the 1.21 update" });
    const name = within(dialog).getByLabelText("Name");
    await user.clear(name);
    await user.type(name, "Renamed");
    await user.click(within(dialog).getByLabelText("Locked"));
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(sent).toEqual([{ name: "Renamed", locked: true }]));
  });

  // AC: SPEC-0006 AC-28
  it("deletes after a confirmation and keeps the dialog open on an error", async () => {
    signIn();
    serve({ backups: [makeBackup()] });
    let calls = 0;
    network.use(
      onDelete("/api/client/servers/{server_id}/backups/{backup_id}", () => {
        calls += 1;
        return calls === 1 ? problem("backup_busy") : new Response(null, { status: 202 });
      }),
    );
    const { user } = renderApp(PAGE);
    const menu = await openRowMenu(user, "Before the 1.21 update");
    await user.click(within(menu).getByRole("menuitem", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog", {
      name: "Delete Before the 1.21 update?",
    });
    await user.click(within(dialog).getByRole("button", { name: "Delete backup" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "The backup is still in progress or its outcome is not proven yet.",
    );
    await user.click(within(dialog).getByRole("button", { name: "Delete backup" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(calls).toBe(2);
  });

  // AC: SPEC-0006 AC-28
  it("explains merge and replace and needs a confirmation for replace", async () => {
    signIn();
    serve({ backups: [makeBackup()], server: { runtime_state: "running" } });
    const sent: unknown[] = [];
    network.use(
      onPost("/api/client/servers/{server_id}/backups/{backup_id}/restore", async ({ request }) => {
        sent.push(await request.json());
        return json(
          {
            id: "rst_01jd0000000000000000000001",
            server_id: SERVER_ID,
            backup_id: makeBackup().id,
            mode: "replace" as const,
            state: "pending" as const,
            phase_reached: null,
            error_type: null,
            created_at: "2026-11-23T10:00:00Z",
          },
          202,
        );
      }),
    );
    const { user } = renderApp(PAGE);
    const trigger = await screen.findByRole("button", { name: "Restore Before the 1.21 update" });
    await user.click(trigger);
    const dialog = await screen.findByRole("dialog", { name: "Restore this backup?" });
    expect(dialog).toHaveTextContent("The server is stopped first.");
    expect(within(dialog).getByLabelText("Merge")).toHaveAccessibleDescription(
      /Files that are not in the backup stay\./,
    );
    await user.click(within(dialog).getByLabelText("Replace"));
    expect(within(dialog).getByLabelText("Replace")).toHaveAccessibleDescription(
      /All current files are replaced/,
    );
    // TASK-0456: without the safety rope this is the plain restore.
    await user.click(within(dialog).getByLabelText("Back up the current state first"));
    await user.click(
      within(dialog).getByRole("button", { name: "Replace all files without a backup" }),
    );
    expect(within(dialog).getByRole("alert")).toHaveTextContent(
      "Confirm that all current files are replaced.",
    );
    expect(sent).toEqual([]);
    await user.click(
      within(dialog).getByLabelText("I understand that all current files are replaced."),
    );
    await user.click(
      within(dialog).getByRole("button", { name: "Replace all files without a backup" }),
    );
    await waitFor(() => expect(sent).toEqual([{ mode: "replace" }]));
    // TASK-0456: the trigger may be disabled now; focus goes to the status line.
    await waitFor(() =>
      expect(
        screen.getByText("The restore of “Before the 1.21 update” was started."),
      ).toHaveFocus(),
    );
  });

  it.each([
    ["backup_too_large", "The backup is larger than the server's disk limit."],
    ["restore_space_insufficient", "There is not enough free disk space to merge"],
    ["server_installing", "The server is being installed."],
    ["node_offline", "The node is offline."],
  ] as const)("shows the restore error %s", async (code, text) => {
    signIn();
    serve({ backups: [makeBackup()] });
    network.use(
      onPost("/api/client/servers/{server_id}/backups/{backup_id}/restore", () => problem(code)),
    );
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Restore Before the 1.21 update" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByLabelText("Back up the current state first"));
    await user.click(within(dialog).getByRole("button", { name: "Merge files without a backup" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(text);
  });

  // AC: SPEC-0006 AC-28
  it("shows the restoring banner with progress and blocks the actions", async () => {
    signIn();
    serve({
      backups: [makeBackup()],
      server: {
        restore_state: "running",
        restore_progress: {
          operation_id: "rst_01jd0000000000000000000001",
          bytes_done: 0,
          bytes_total: 0,
          permille: 0,
          updated_at: "2026-11-23T10:00:00Z",
        },
      },
    });
    const { user } = renderApp(PAGE);
    expect(await screen.findByText("A backup is being restored")).toBeInTheDocument();
    expect(screen.getByText(/the total size is still being measured/)).toBeInTheDocument();
    const create = screen.getByRole("button", { name: "Create backup" });
    expect(create).toBeDisabled();
    expect(create).toHaveAccessibleDescription(
      "New backups, restores and deletions are possible again after the restore.",
    );
    expect(
      await screen.findByRole("button", { name: "Restore Before the 1.21 update" }),
    ).toBeDisabled();
    const menu = await openRowMenu(user, "Before the 1.21 update");
    expect(within(menu).getByRole("menuitem", { name: "Delete" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
  });

  // AC: SPEC-0006 AC-28
  it("explains a failed restore", async () => {
    signIn();
    serve({ server: { restore_state: "failed" } });
    renderApp(PAGE);
    expect(await screen.findByText("The last restore failed")).toBeInTheDocument();
  });

  // AC: SPEC-0006 AC-28
  it("prepares a download, then submits the token as a form POST", async () => {
    signIn();
    serve({ backups: [makeBackup()] });
    const ready = makeGrant({
      state: "ready",
      url: "https://node-1.example.com:8443/api/servers/srv_01jd0000000000000000000001/backups/bkp_01jd0000000000000000000001/download",
      token: "EXAMPLE.backup-download.token",
    });
    let polls = 0;
    network.use(
      onPost("/api/client/servers/{server_id}/backups/{backup_id}/download", () =>
        json(makeGrant(), 202),
      ),
      onGet("/api/client/servers/{server_id}/backups/{backup_id}/downloads/{download_id}", () => {
        polls += 1;
        return json(polls === 1 ? makeGrant() : ready);
      }),
    );
    const submitted: { action: string; token: string | null }[] = [];
    vi.spyOn(HTMLFormElement.prototype, "submit").mockImplementation(function (
      this: HTMLFormElement,
    ) {
      submitted.push({
        action: this.action,
        token: (this.elements.namedItem("token") as HTMLInputElement | null)?.value ?? null,
      });
    });
    const { user, queryClient } = renderApp(PAGE);
    // TASK-0306: the download starts from the row menu.
    const menu = await openRowMenu(user, "Before the 1.21 update");
    await user.click(within(menu).getByRole("menuitem", { name: "Download" }));
    expect(
      await screen.findByText("The node is preparing the download of Before the 1.21 update."),
    ).toBeInTheDocument();
    const save = await screen.findByRole(
      "button",
      { name: "Save the file of Before the 1.21 update" },
      { timeout: 5_000 },
    );
    expect(
      screen.getByText(/The download of Before the 1.21 update is ready until/),
    ).toBeInTheDocument();
    // S-13: the token is never in the query cache or the page.
    expect(serializedQueryCache(queryClient)).not.toContain("EXAMPLE.backup-download.token");
    expect(document.body.innerHTML).not.toContain("EXAMPLE.backup-download.token");
    await user.click(save);
    expect(submitted).toEqual([{ action: ready.url, token: "EXAMPLE.backup-download.token" }]);
    expect(document.querySelector("form[hidden]")).toBeNull();
    expect(screen.getByText("The download has started.")).toBeInTheDocument();
  });

  // AC: SPEC-0006 AC-28
  it("offers a new grant when the grant expired or failed", async () => {
    signIn();
    serve({ backups: [makeBackup()] });
    const answers: BackupDownloadGrant[] = [
      makeGrant({ state: "expired", expires_at: "2026-11-23T09:00:00Z" }),
      makeGrant({ state: "failed", error_type: "urn:halvo:problem:backup_repository_busy" }),
    ];
    network.use(
      onPost("/api/client/servers/{server_id}/backups/{backup_id}/download", () =>
        json(answers.shift() ?? makeGrant(), 202),
      ),
    );
    const { user } = renderApp(PAGE);
    const menu = await openRowMenu(user, "Before the 1.21 update");
    await user.click(within(menu).getByRole("menuitem", { name: "Download" }));
    expect(
      await screen.findByText(
        "The download link of Before the 1.21 update expired. Prepare it again.",
      ),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Prepare again" }));
    expect(
      await screen.findByText(
        "The backup storage is busy with maintenance. Try again in a few minutes.",
      ),
    ).toBeInTheDocument();
  });

  // AC: SPEC-0006 AC-28
  it("tells admins when no target exists and recovery words are missing", async () => {
    signIn();
    serve({
      targets: [],
      recovery: makeRecoveryStatus({ configured: false, fingerprint: null }),
    });
    renderApp(PAGE);
    // TASK-0306: each notice is one line with its link.
    const noTarget = await screen.findByText(/^No backup target is set up/);
    expect(noTarget.closest("[data-notice=no-target]")).not.toBeNull();
    expect(screen.getByRole("link", { name: "Set up backup targets" })).toHaveAttribute(
      "href",
      "/admin/backups/targets",
    );
    const recovery = await screen.findByText(/The instance has no recovery words\./);
    expect(
      within(recovery.closest("[data-notice=recovery-missing]") as HTMLElement).getByRole("link", {
        name: "Open the recovery status",
      }),
    ).toHaveAttribute("href", "/admin/backups/recovery");
  });

  // Task: TASK-0306 AC-03
  it("opens the backup mails in a side sheet and saves them there", async () => {
    signIn();
    serve();
    const sent: unknown[] = [];
    network.use(
      onGet("/api/client/servers/{server_id}/notification-settings", () =>
        json({ backup_finished_manual: false, backup_finished_scheduled: false }),
      ),
      onPatch("/api/client/servers/{server_id}/notification-settings", async ({ request }) => {
        const body = await request.json();
        sent.push(body);
        return json(body);
      }),
    );
    const { user } = renderApp(PAGE);
    // The app header's bell is "Notifications"; this button names whose notifications.
    const trigger = await screen.findByRole("button", { name: "Backup notifications" });
    expect(trigger).toHaveTextContent("Notifications");
    await user.click(trigger);
    const sheet = await screen.findByRole("dialog", { name: "Backup mails" });
    await user.click(await within(sheet).findByLabelText("Manual backups"));
    await user.click(within(sheet).getByRole("button", { name: "Save" }));
    expect(await within(sheet).findByText("Your mail settings were saved.")).toBeInTheDocument();
    expect(sent).toEqual([{ backup_finished_manual: true, backup_finished_scheduled: false }]);
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(trigger).toHaveFocus();
  });

  // AC: SPEC-0006 AC-28
  // AC: SPEC-0006 AC-30
  it("wraps long German names at 320 px without losing text", async () => {
    signIn();
    serve();
    renderApp(PAGE, { locale: "de" });
    const rows = await backupRows("Backups von Lobby");
    expect(
      within(rows[0] as HTMLElement).getByText(
        "Läuft gerade: Sicherung der Hauptwelt mit sehr langem Namen vor dem großen Umbau",
      ),
    ).toHaveClass("break-words");
  });
});
