// TASK-0589: deleting all backups at once, the two checksums, and a download
// that is prepared, canceled or resumed.
import { screen, waitFor, within } from "@testing-library/react";
import { HttpResponse } from "msw";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { BackupDownloadGrant } from "@/features/backups/backup-model";
import type { Backup } from "@/lib/api";
import {
  backupId,
  makeBackup,
  makeBackupTarget,
  makeGrant,
  makeRecoveryStatus,
} from "@/mocks/backup-fixtures";
import { makeServer, makeUser } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const PAGE = "/servers/srv_01jd0000000000000000000001/backups";
const READ = ["server.details.read", "server.backups.read", "server.backups.download"];
const ALL = [...READ, "server.backups.create", "server.backups.delete", "server.backups.restore"];
const DOWNLOAD = "/api/client/servers/{server_id}/backups/{backup_id}/download";
const GRANT = "/api/client/servers/{server_id}/backups/{backup_id}/downloads/{download_id}";
const SHA = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08";

/** Serves the list from a function, so that a test can change it between two reads. */
function serve(backups: () => Backup[], permissions = ALL) {
  network.use(
    onGet("/api/client/servers/{server_id}", () =>
      json(
        makeServer({
          backup_limit: 10,
          effective_permissions: permissions,
          ...(permissions === ALL ? {} : { access: "subuser" as const }),
        }),
      ),
    ),
    onGet("/api/client/servers/{server_id}/backups", () => json({ data: backups() })),
    onGet("/api/application/backup-targets", () => json({ data: [makeBackupTarget()] })),
    onGet("/api/application/recovery", () => json(makeRecoveryStatus())),
  );
}

const three = () => [
  makeBackup({ id: backupId(1), name: "Monday" }),
  makeBackup({ id: backupId(2), name: "Tuesday" }),
  makeBackup({ id: backupId(3), name: "Wednesday" }),
];

type User = ReturnType<typeof renderApp>["user"];

async function openDeleteAll(user: User) {
  await user.click(await screen.findByRole("button", { name: "More actions for all backups" }));
  await user.click(await screen.findByRole("menuitem", { name: "Delete all backups" }));
  return screen.findByRole("alertdialog", { name: "Delete all backups of Lobby?" });
}

async function startDownload(user: User) {
  await user.click(await screen.findByRole("button", { name: "More actions for Monday" }));
  await user.click(await screen.findByRole("menuitem", { name: "Download" }));
}

afterEach(() => {
  vi.restoreAllMocks();
});

// Task: TASK-0589 AC-03
describe("deleting all backups", () => {
  it("says what is deleted, deletes after the confirmation only and says that it started", async () => {
    signIn();
    let backups = [
      ...three(),
      // Its deletion runs already: it is not counted again.
      makeBackup({ id: backupId(4), name: "Old", deletion_state: "pending" }),
    ];
    serve(() => backups);
    let calls = 0;
    network.use(
      onDelete("/api/client/servers/{server_id}/backups", () => {
        calls += 1;
        backups = backups.map((backup) => ({ ...backup, deletion_state: "pending" as const }));
        return new Response(null, { status: 202 });
      }),
    );
    const { user } = renderApp(PAGE);
    let dialog = await openDeleteAll(user);
    expect(dialog).toHaveTextContent(
      "Every backup of this server is removed from the backup storage: 3 at the moment, and any that is added before the deletion starts.",
    );
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "More actions for all backups" })).toHaveFocus(),
    );
    expect(calls).toBe(0);

    dialog = await openDeleteAll(user);
    await user.click(within(dialog).getByRole("button", { name: "Delete all backups" }));
    // The panel names no number, and it can be another one than the page knew.
    expect(await screen.findByText("The deletion of all backups has started.")).toBeInTheDocument();
    expect(calls).toBe(1);
    // Nothing is left to delete, so the menu is gone and the heading has the focus.
    await waitFor(() => expect(screen.getByRole("heading", { name: "Backups" })).toHaveFocus());
    expect(screen.queryByRole("button", { name: "More actions for all backups" })).toBeNull();
  });

  it("names the backups in the way before anything is sent", async () => {
    signIn();
    serve(() => [
      ...three(),
      makeBackup({ id: backupId(5), name: "<b>Keep</b>", locked: true }),
      makeBackup({ id: backupId(6), name: "In work", state: "running" }),
    ]);
    const { user } = renderApp(PAGE);
    const dialog = await openDeleteAll(user);
    const items = within(dialog).getAllByRole("listitem");
    expect(items.map((item) => item.textContent)).toEqual([
      "<b>Keep</b> (locked: unlock it first)",
      "In work (still in progress: wait until it has finished)",
    ]);
    expect(within(dialog).getByRole("button", { name: "Delete all backups" })).toBeDisabled();
  });

  it("names the backup that a refusal found, although the page did not know it", async () => {
    signIn();
    let backups = three();
    let refusals = 0;
    serve(() => backups);
    network.use(
      onDelete("/api/client/servers/{server_id}/backups", () => {
        refusals += 1;
        // Somebody locked it a moment ago.
        backups = backups.map((backup) =>
          backup.name === "Tuesday" ? { ...backup, locked: true } : backup,
        );
        return problem("backup_locked");
      }),
    );
    const { user } = renderApp(PAGE);
    const dialog = await openDeleteAll(user);
    const confirm = within(dialog).getByRole("button", { name: "Delete all backups" });
    await user.click(confirm);
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("Nothing was deleted");
    expect(within(dialog).getByRole("listitem")).toHaveTextContent("Tuesday (locked");
    expect(confirm).toHaveFocus();
    expect(refusals).toBe(1);
    // The list still has all three.
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("table").querySelectorAll("tbody tr[data-backup]")).toHaveLength(3);
  });

  it("explains a storage in use, which no single backup causes", async () => {
    signIn();
    serve(three);
    network.use(
      onDelete("/api/client/servers/{server_id}/backups", () => problem("backup_repository_busy")),
    );
    const { user } = renderApp(PAGE);
    const dialog = await openDeleteAll(user);
    await user.click(within(dialog).getByRole("button", { name: "Delete all backups" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "Nothing was deleted: the storage of these backups is in use",
    );
  });

  it("does not claim a failure when no answer came, and reads the list again", async () => {
    signIn();
    let backups = three();
    serve(() => backups);
    network.use(
      onDelete("/api/client/servers/{server_id}/backups", () => {
        backups = backups.map((backup) => ({ ...backup, deletion_state: "pending" as const }));
        return HttpResponse.error() as never;
      }),
    );
    const { user } = renderApp(PAGE);
    const dialog = await openDeleteAll(user);
    await user.click(within(dialog).getByRole("button", { name: "Delete all backups" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "it is unknown whether the deletion has started",
    );
    // The list behind the dialog shows that it has: there is nothing left for the menu.
    await waitFor(() =>
      expect(
        screen.queryByRole("button", { name: "More actions for all backups", hidden: true }),
      ).toBeNull(),
    );
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(document.body).not.toHaveFocus();
  });

  it("reads the list again after any refusal", async () => {
    signIn();
    let backups = three();
    serve(() => backups);
    network.use(
      onDelete("/api/client/servers/{server_id}/backups", () => {
        backups = [...backups, makeBackup({ id: backupId(4), name: "Thursday" })];
        return problem("backup_repository_busy");
      }),
    );
    const { user } = renderApp(PAGE);
    const dialog = await openDeleteAll(user);
    await user.click(within(dialog).getByRole("button", { name: "Delete all backups" }));
    await within(dialog).findByRole("alert");
    await waitFor(() => expect(dialog).toHaveTextContent("backup storage: 4 at the moment"));
  });

  it("is not offered without the permission", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000002", username: "p", root_admin: false }));
    serve(three, READ);
    renderApp(PAGE);
    await screen.findByRole("table");
    expect(screen.queryByRole("button", { name: "More actions for all backups" })).toBeNull();
  });
});

describe("the checksums of a backup", () => {
  async function details(backup: Backup) {
    signIn();
    serve(() => [backup]);
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Details of Monday" }));
    return screen.findByRole("region", { name: "Checksums" });
  }

  // AC: SPEC-0006 AC-73
  it("tells the checksum of the file from the one of the content", async () => {
    const region = await details(
      makeBackup({
        name: "Monday",
        archive_sha256: SHA,
        archive_sha256_at: "2026-11-23T09:00:00Z",
        content_digest: `restic-tree:${"ab".repeat(32)}`,
      }),
    );
    const file = region.querySelector("[data-checksum=file]") as HTMLElement;
    expect(file).toHaveTextContent(SHA);
    expect(file).toHaveTextContent("Compare it with the file you downloaded");
    const content = region.querySelector("[data-checksum=content]") as HTMLElement;
    expect(content).toHaveTextContent(`restic-tree:${"ab".repeat(32)}`);
    expect(content).toHaveTextContent("It does not match the downloaded file.");
    expect(
      within(file).getByRole("button", { name: "Copy the checksum of the download file" }),
    ).toBeInTheDocument();
    expect(
      within(content).getByRole("button", { name: "Copy the checksum of the saved content" }),
    ).toBeInTheDocument();
  });

  it("says so when the panel has none, and offers nothing to copy", async () => {
    const region = await details(makeBackup({ name: "Monday", archive_sha256: null }));
    // Nothing the reader does brings it, so the text does not suggest it.
    expect(region).toHaveTextContent(
      "Not available: this version does not compute a checksum of the file.",
    );
    expect(region).toHaveTextContent("Not recorded for this backup.");
    expect(within(region).queryByRole("button")).toBeNull();
  });
});

describe("preparing a download", () => {
  function grants(grant: BackupDownloadGrant) {
    network.use(
      onPost(DOWNLOAD, () => json(makeGrant({ progress_bytes: 0 }), 202)),
      onGet(GRANT, () => json(grant)),
    );
  }

  // AC: SPEC-0006 AC-73
  it("shows the progress and cancels it on the node", async () => {
    signIn();
    serve(three);
    grants(makeGrant({ progress_bytes: 5 * 1024 * 1024 }));
    let canceled = "";
    network.use(
      onDelete(GRANT, ({ params }) => {
        canceled = params.download_id;
        return new Response(null, { status: 204 });
      }),
    );
    const { user } = renderApp(PAGE);
    await startDownload(user);
    expect(await screen.findByText("5 MiB written so far.", {}, { timeout: 5_000 })).toBeVisible();
    // The bytes change every second: a screen reader does not hear each of them.
    expect(screen.getByText("5 MiB written so far.").closest("[role=status]")).toBeNull();
    await user.click(screen.getByRole("button", { name: "Cancel the preparation of Monday" }));
    expect(await screen.findByText("The preparation was canceled.")).toBeInTheDocument();
    expect(canceled).toBe("bdl_01jd0000000000000000000001");
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "More actions for Monday" })).toHaveFocus(),
    );
  });

  it("does not claim a cancel that the panel cannot do yet", async () => {
    signIn();
    serve(three);
    grants(makeGrant());
    network.use(onDelete(GRANT, () => problem("not_implemented")));
    const { user } = renderApp(PAGE);
    await startDownload(user);
    await user.click(
      await screen.findByRole("button", { name: "Cancel the preparation of Monday" }),
    );
    expect(await screen.findByText(/This panel cannot stop the node yet/)).toBeInTheDocument();
    expect(screen.queryByText("The preparation was canceled.")).toBeNull();
  });

  it("keeps waiting when the cancel fails", async () => {
    signIn();
    serve(three);
    grants(makeGrant());
    network.use(onDelete(GRANT, () => problem("internal")));
    const { user } = renderApp(PAGE);
    await startDownload(user);
    const cancel = await screen.findByRole("button", { name: "Cancel the preparation of Monday" });
    await user.click(cancel);
    expect(
      await screen.findByText("An unexpected error occurred on the panel."),
    ).toBeInTheDocument();
    expect(cancel).toBeInTheDocument();
  });

  // AC: SPEC-0006 AC-73
  it.each([
    [
      { resumable: true, size_bytes: 2 * 1024 ** 3, sha256: SHA },
      "2 GiB. An interrupted download can be continued.",
      /continue it in your browser's download list/,
    ],
    // A panel that only streams leaves the fields out.
    [
      {},
      "If the download breaks off, it starts again from the beginning.",
      /^The download has started\.$/,
    ],
  ])("says whether an interrupted download can be continued (%#)", async (file, note, started) => {
    signIn();
    serve(three);
    grants(
      makeGrant({
        state: "ready",
        url: "https://node-1.example.com:8443/api/servers/x/backups/y/download",
        token: "EXAMPLE.backup-download.token",
        ...file,
      }),
    );
    const submit = vi.spyOn(HTMLFormElement.prototype, "submit").mockImplementation(() => {});
    const { user } = renderApp(PAGE);
    await startDownload(user);
    const save = await screen.findByRole(
      "button",
      { name: "Save the file of Monday" },
      { timeout: 5_000 },
    );
    expect(
      screen.getByText((_, element) => element?.hasAttribute("data-download-resumable") === true),
    ).toHaveTextContent(note);
    await user.click(save);
    expect(submit).toHaveBeenCalledTimes(1);
    expect(await screen.findByText(started)).toBeInTheDocument();
    const shown = document.querySelector("[data-download-sha256]");
    if ("sha256" in file) expect(shown).toHaveTextContent(SHA);
    else expect(shown).toBeNull();
  });
});
