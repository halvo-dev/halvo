// Regression tests for the Codex cross-review of 767acc6 (TASK-0058): exact
// budgets, the restore banner on the file pages, cache refresh after an admin
// restore, polling of failed deletions, the download expiry check, the target
// name limit and the neutral backup_busy text.
import { act, screen, waitFor, within } from "@testing-library/react";
import { HttpResponse } from "msw";
import { afterEach, describe, expect, it, vi } from "vitest";
import { isBackupSettling } from "@/features/backups/backup-model";
import { serverKeys } from "@/features/servers/server-queries";
import type { Backup, Schemas, Server } from "@/lib/api";
import { activateLocale, i18n } from "@/lib/i18n";
import { problemMessage } from "@/lib/problem-messages";
import { makeAdminBackup, makeBackup, makeBackupTarget, makeGrant } from "@/mocks/backup-fixtures";
import { onDaemonGet } from "@/mocks/daemon-http";
import { makeResourceNode, makeServer } from "@/mocks/fixtures";
import { json, onGet, onPatch, onPost } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { FILES_URL, serveFiles } from "@/test/files";
import { server as network } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

vi.mock("@/features/files/code-editor", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/features/files/code-editor")>()),
  supportsShadowEditor: () => false,
}));

const SERVER_ID = "srv_01jd0000000000000000000001";
const NODE_ID = "node_01jd0000000000000000000001";
const GIB = 1024 ** 3;
const RUNNING_RESTORE: Partial<Server> = { restore_state: "running", restore_progress: null };

afterEach(() => {
  vi.restoreAllMocks();
});

describe("budgets keep their exact bytes (review P2)", () => {
  it("does not resend unchanged target budgets on a rename", async () => {
    signIn();
    const target = makeBackupTarget({ max_bytes: 1_342_177_280, min_free_bytes: 268_435_456 });
    const sent: Schemas["BackupTargetUpdate"][] = [];
    network.use(
      onGet("/api/application/backup-targets", () => json({ data: [target] })),
      onPatch("/api/application/backup-targets/{target_id}", async ({ request }) => {
        sent.push(await request.json());
        return json(target);
      }),
    );
    const { user } = renderApp("/admin/backups/targets");
    await user.click(await screen.findByRole("button", { name: "Edit Gateway disk" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByLabelText("Limit for the target (GiB, optional)")).toHaveValue(
      "1.25",
    );
    expect(within(dialog).getByLabelText("Keep free (GiB, optional)")).toHaveValue("0.25");
    const name = within(dialog).getByLabelText("Name");
    await user.clear(name);
    await user.type(name, "Renamed");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toMatchObject({ name: "Renamed" });
    expect(sent[0]).not.toHaveProperty("max_bytes");
    expect(sent[0]).not.toHaveProperty("min_free_bytes");
  });

  it("sends a changed target budget in bytes", async () => {
    signIn();
    const target = makeBackupTarget({ max_bytes: 1_342_177_280, min_free_bytes: null });
    const sent: Schemas["BackupTargetUpdate"][] = [];
    network.use(
      onGet("/api/application/backup-targets", () => json({ data: [target] })),
      onPatch("/api/application/backup-targets/{target_id}", async ({ request }) => {
        sent.push(await request.json());
        return json(target);
      }),
    );
    const { user } = renderApp("/admin/backups/targets");
    await user.click(await screen.findByRole("button", { name: "Edit Gateway disk" }));
    const dialog = await screen.findByRole("dialog");
    const limit = within(dialog).getByLabelText("Limit for the target (GiB, optional)");
    await user.clear(limit);
    await user.type(limit, "2");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.max_bytes).toBe(2 * GIB);
    expect(sent[0]).not.toHaveProperty("min_free_bytes");
  });

  it("keeps the node-local budget when another backup setting changes", async () => {
    signIn();
    serveAdminServers([]);
    const node = makeResourceNode();
    const settings = node.settings;
    if (settings === undefined) throw new Error("fixture settings missing");
    const withBudget = {
      ...node,
      settings: { ...settings, backup_upload_limit_kib: 0, backup_local_max_bytes: 1_610_612_736 },
    };
    const sent: Schemas["NodeSettingsUpdate"][] = [];
    network.use(
      onGet("/api/application/nodes/{node_id}", () => json(withBudget)),
      onPatch("/api/application/nodes/{node_id}", async ({ request }) => {
        sent.push(await request.json());
        return json(withBudget);
      }),
    );
    const { user } = renderApp(`/admin/nodes/${NODE_ID}?tab=settings`);
    const local = await screen.findByLabelText("Space for backups on the node (GiB)");
    expect(local).toHaveValue(1.5);
    const upload = screen.getByLabelText("Upload limit (KiB/s)");
    await user.clear(upload);
    await user.type(upload, "2048");
    await user.click(screen.getByRole("button", { name: "Save the backup settings" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toMatchObject({ backup_upload_limit_kib: 2048, backup_local_max_bytes: null });
  });
});

describe("restore on the file pages (review P2)", () => {
  it("shows the banner in the file browser and hides writes, listing stays", async () => {
    signIn();
    serveFiles();
    network.use(onGet("/api/client/servers/{server_id}", () => json(makeServer(RUNNING_RESTORE))));
    renderApp(`${FILES_URL}?path=.`);
    expect(await screen.findByText("A backup is being restored")).toBeInTheDocument();
    expect(await screen.findByRole("table")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "New folder" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Upload files" })).toBeNull();
  });

  it("keeps the unsaved editor buffer and blocks saving while a restore starts", async () => {
    signIn();
    serveFiles();
    network.use(
      onDaemonGet(
        "/api/servers/{server_id}/fs/content",
        () =>
          new HttpResponse(new TextEncoder().encode("motd=hello\n").buffer, {
            headers: { "Content-Type": "application/octet-stream", ETag: '"v1"' },
          }),
      ),
    );
    const { user, queryClient } = renderApp(`${FILES_URL}/edit?path=server.properties`);
    const editor = await screen.findByLabelText("Content of server.properties");
    await user.type(editor, "x");
    network.use(onGet("/api/client/servers/{server_id}", () => json(makeServer(RUNNING_RESTORE))));
    await act(() => queryClient.invalidateQueries({ queryKey: serverKeys.detail(SERVER_ID) }));
    expect(await screen.findByText("A backup is being restored")).toBeInTheDocument();
    const save = screen.getByRole("button", { name: "Save" });
    expect(save).toBeDisabled();
    expect(save).toHaveAccessibleDescription(/Saving is possible again after the restore\./);
    expect(screen.getByLabelText("Content of server.properties")).toHaveValue("motd=hello\nx");
    expect(screen.getByText("Unsaved changes")).toBeInTheDocument();
  });
});

describe("admin restore refreshes the receiving server (review P2)", () => {
  it("shows the restore on the server page from a warm cache", async () => {
    signIn();
    let restoring = false;
    serveAdminServers([makeServer()]);
    network.use(
      onGet("/api/client/servers/{server_id}", () =>
        json(makeServer(restoring ? RUNNING_RESTORE : {})),
      ),
      onGet("/api/client/servers/{server_id}/backups", () => json({ data: [makeBackup()] })),
      onGet("/api/application/backups", () =>
        json({ data: [makeAdminBackup()], next_cursor: null }),
      ),
      onGet("/api/application/nodes", () => json({ data: [], next_cursor: null })),
      onPost("/api/application/backups/{backup_id}/restore", () => {
        restoring = true;
        return json(
          {
            id: "rst_01jd0000000000000000000001",
            server_id: SERVER_ID,
            backup_id: makeBackup().id,
            mode: "merge" as const,
            state: "pending" as const,
            phase_reached: null,
            error_type: null,
            created_at: "2026-11-23T10:00:00Z",
          },
          202,
        );
      }),
    );
    const { user, router, queryClient } = renderApp(`/servers/${SERVER_ID}/backups`);
    // The app's 30 s staleTime (src/lib/query-client.ts): a warm cache is not refetched on mount.
    queryClient.setDefaultOptions({ queries: { staleTime: 30_000, retry: false } });
    await screen.findByRole("table", { name: "Backups of Lobby" });
    await act(() => router.navigate({ to: "/admin/backups" }));
    await user.click(
      await screen.findByRole("button", { name: "Actions for Before the 1.21 update" }),
    );
    await user.click(await screen.findByRole("menuitem", { name: "Restore into a server" }));
    const dialog = await screen.findByRole("dialog");
    await within(dialog).findByLabelText("Server");
    await user.click(within(dialog).getByLabelText(/^Merge:/));
    await user.click(within(dialog).getByRole("button", { name: "Start the restore" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await act(() =>
      router.navigate({ to: "/servers/$serverId/backups", params: { serverId: SERVER_ID } }),
    );
    expect(await screen.findByText("A backup is being restored")).toBeInTheDocument();
  });
});

describe("failed deletions keep polling (review P2, D89)", () => {
  it("treats every deletion state as settling", () => {
    for (const deletion_state of ["cancel_requested", "pending", "failed"] as const) {
      expect(isBackupSettling(makeBackup({ deletion_state }))).toBe(true);
    }
    expect(isBackupSettling(makeBackup())).toBe(false);
  });

  it("follows failed → pending → removed without a reload", async () => {
    signIn();
    const answers: Backup[][] = [
      [makeBackup({ deletion_state: "failed" })],
      [makeBackup({ deletion_state: "pending" })],
      [],
    ];
    network.use(
      onGet("/api/client/servers/{server_id}", () => json(makeServer({ backup_limit: 10 }))),
      onGet("/api/client/servers/{server_id}/backups", () =>
        json({ data: answers.length > 1 ? (answers.shift() ?? []) : (answers[0] ?? []) }),
      ),
    );
    renderApp(`/servers/${SERVER_ID}/backups`);
    expect(await screen.findByText("Deletion failed, retrying")).toBeInTheDocument();
    expect(await screen.findByText("Deleting", {}, { timeout: 6_000 })).toBeInTheDocument();
    expect(await screen.findByText("No backups yet", {}, { timeout: 6_000 })).toBeInTheDocument();
  }, 20_000);
});

describe("download expiry is checked at submit (review P2, D82)", () => {
  it("does not submit when the clock passed expires_at without a timer firing", async () => {
    signIn();
    network.use(
      onGet("/api/client/servers/{server_id}", () => json(makeServer({ backup_limit: 10 }))),
      onGet("/api/client/servers/{server_id}/backups", () => json({ data: [makeBackup()] })),
    );
    const expiresAt = Date.now() + 600_000;
    network.use(
      onPost("/api/client/servers/{server_id}/backups/{backup_id}/download", () =>
        json(
          makeGrant({
            state: "ready",
            url: "https://node-1.example.com:8443/api/servers/srv_01jd0000000000000000000001/backups/bkp_01jd0000000000000000000001/download",
            token: "EXAMPLE.backup-download.token",
            expires_at: new Date(expiresAt).toISOString(),
          }),
          202,
        ),
      ),
    );
    const submit = vi.spyOn(HTMLFormElement.prototype, "submit").mockImplementation(() => {});
    const { user } = renderApp(`/servers/${SERVER_ID}/backups`);
    // TASK-0306: the download starts from the row menu.
    await user.click(
      await screen.findByRole("button", { name: "More actions for Before the 1.21 update" }),
    );
    await user.click(await screen.findByRole("menuitem", { name: "Download" }));
    const save = await screen.findByRole("button", {
      name: "Save the file of Before the 1.21 update",
    });
    vi.spyOn(Date, "now").mockReturnValue(expiresAt + 1);
    await user.click(save);
    expect(submit).not.toHaveBeenCalled();
    expect(
      await screen.findByText(
        "The download link of Before the 1.21 update expired. Prepare it again.",
      ),
    ).toBeInTheDocument();
  });
});

describe("target names up to 191 characters (review P2)", () => {
  it("saves an existing long name and refuses 192 characters", async () => {
    signIn();
    const long = `Sicherungsziel-${"x".repeat(160)}`;
    const target = makeBackupTarget({ name: long });
    const sent: Schemas["BackupTargetUpdate"][] = [];
    network.use(
      onGet("/api/application/backup-targets", () => json({ data: [target] })),
      onPatch("/api/application/backup-targets/{target_id}", async ({ request }) => {
        sent.push(await request.json());
        return json(target);
      }),
    );
    const { user } = renderApp("/admin/backups/targets");
    await user.click(await screen.findByRole("button", { name: `Edit ${long}` }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.name).toBe(long);
    await user.click(await screen.findByRole("button", { name: `Edit ${long}` }));
    const again = await screen.findByRole("dialog");
    const name = within(again).getByLabelText("Name");
    await user.clear(name);
    await user.click(name);
    await user.paste("y".repeat(192));
    await user.click(within(again).getByRole("button", { name: "Save" }));
    expect(name).toHaveAccessibleDescription("Enter a name with 1 to 191 characters.");
    expect(sent).toHaveLength(1);
  });
});

describe("backup_busy text (review P3)", () => {
  it("does not claim a running cancellation", () => {
    activateLocale("en");
    const text = problemMessage(i18n, "backup_busy");
    expect(text).not.toMatch(/cancel/i);
    expect(text).toBe(
      "The backup is still in progress or its outcome is not proven yet. Try again when it has finished.",
    );
    activateLocale("de");
    expect(problemMessage(i18n, "backup_busy")).not.toMatch(/abgebrochen/);
  });
});

describe("active backups cannot be deleted (no cancel in v1)", () => {
  it("disables delete with the reason on the server page", async () => {
    signIn();
    network.use(
      onGet("/api/client/servers/{server_id}", () => json(makeServer({ backup_limit: 10 }))),
      onGet("/api/client/servers/{server_id}/backups", () =>
        json({
          data: [
            makeBackup({ id: "bkp_01jd0000000000000000000005", name: "Läuft", state: "running" }),
            makeBackup({ id: "bkp_01jd0000000000000000000006", name: "Wartet", state: "pending" }),
            makeBackup({ id: "bkp_01jd0000000000000000000007", name: "Offen", state: "uncertain" }),
          ],
        }),
      ),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/backups`);
    for (const name of ["Läuft", "Wartet", "Offen"]) {
      // TASK-0303: delete sits in the row menu.
      await user.click(await screen.findByRole("button", { name: `More actions for ${name}` }));
      const item = await screen.findByRole("menuitem", { name: "Delete" });
      expect(item).toHaveAttribute("aria-disabled", "true");
      expect(item).toHaveAccessibleDescription(
        /cannot be deleted\. Delete it when it has finished or failed\./,
      );
      await user.keyboard("{Escape}");
      await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
    }
    expect(document.body).not.toHaveTextContent(/canceled/i);
  });

  // TASK-0290 (§3.7): the reason is said once, in the menu item itself.
  it("disables admin delete of an active backup", async () => {
    signIn();
    network.use(
      onGet("/api/application/backups", () =>
        json({ data: [makeAdminBackup({ state: "uncertain" })], next_cursor: null }),
      ),
      onGet("/api/application/nodes", () => json({ data: [], next_cursor: null })),
    );
    const { user } = renderApp("/admin/backups");
    await user.click(
      await screen.findByRole("button", { name: "Actions for Before the 1.21 update" }),
    );
    const item = await screen.findByRole("menuitem", { name: /Delete/ });
    expect(item).toHaveAttribute("aria-disabled", "true");
    expect(item).toHaveTextContent("possible once it has finished or failed");
  });
});
