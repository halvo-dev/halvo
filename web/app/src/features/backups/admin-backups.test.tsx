// SPEC-0006 AC-29 and AC-30 (W part), TASK-0058 AC-2 to AC-4, T-B07: targets,
// node binding and usage, the global list with orphan actions, suspicious
// data, recovery status, create from backup, delete with "keep backups", the
// backup limit, and one message per error code of every new operation.
import { operationErrors } from "@halvo/api-client";
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { BackupTarget } from "@/features/backups/backup-model";
import type { AdminServer, Schemas } from "@/lib/api";
import { activateLocale, i18n } from "@/lib/i18n";
import { problemMessage } from "@/lib/problem-messages";
import {
  makeAdminBackup,
  makeBackupTarget,
  makeRecoveryStatus,
  makeRotation,
  makeSuspicious,
} from "@/mocks/backup-fixtures";
import {
  makeAdminServer,
  makeEggRecord,
  makeNode,
  makeResourceNode,
  makeServer,
  makeTestEggDefinition,
  makeUser,
  TEST_EGG_ID,
} from "@/mocks/fixtures";
import { json, onDelete, onGet, onPatch, onPost, onPut, problem } from "@/mocks/http";
import { clientServerFor } from "@/mocks/merged-server-page";
import { renderApp, signIn } from "@/test/app";
import { serveEggs } from "@/test/eggs";
import { server as network } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const NODE_ID = "node_01jd0000000000000000000001";
const SERVER_ID = "srv_01jd0000000000000000000001";

/** Every operation of SPEC-0006 § Contract delta. */
const BACKUP_OPERATIONS = [
  "listBackups",
  "createBackup",
  "getBackup",
  "updateBackup",
  "deleteBackup",
  "restoreBackup",
  "createBackupDownload",
  "getBackupDownload",
  "listBackupTargets",
  "createBackupTarget",
  "getBackupTarget",
  "updateBackupTarget",
  "deleteBackupTarget",
  "testBackupTarget",
  "setNodeBackupTarget",
  "rotateBackupRepositoryCredential",
  "moveBackupRepository",
  "listAdminBackups",
  "getBackupDescription",
  "updateAdminBackup",
  "deleteAdminBackup",
  "restoreAdminBackup",
  "forceFailBackup",
  "listSuspiciousBackups",
  "reviewSuspiciousBackup",
  "getRecoveryStatus",
  "updateServerFeatureLimits",
] as const;

describe("error messages (TASK-0058 AC-4)", () => {
  // AC: SPEC-0006 AC-29
  it("has its own text for every error code of every new operation", () => {
    activateLocale("en");
    const missing: string[] = [];
    for (const operation of BACKUP_OPERATIONS) {
      const codes = operationErrors[operation];
      expect(codes, operation).toBeDefined();
      for (const code of codes ?? []) {
        if (problemMessage(i18n, code) === code) missing.push(`${operation}: ${code}`);
      }
    }
    expect(missing).toEqual([]);
  });
});

describe("/admin/backups (AC-29)", () => {
  function serveList(backups = [makeAdminBackup()]) {
    const queries: string[] = [];
    network.use(
      onGet("/api/application/backups", ({ request }) => {
        queries.push(new URL(request.url).search);
        return json({ data: backups, next_cursor: null });
      }),
      onGet("/api/application/nodes", () => json({ data: [makeNode()], next_cursor: null })),
    );
    return queries;
  }

  /** Opens the row menu of `name` and returns it. */
  async function openMenu(user: ReturnType<typeof renderApp>["user"], name: string) {
    await user.click(await screen.findByRole("button", { name: `Actions for ${name}` }));
    return screen.findByRole("menu");
  }

  // AC: SPEC-0006 AC-29
  // Task: TASK-0290 AC-01
  it("lists backups in a table, filters through the URL and links orphans' actions", async () => {
    signIn();
    const orphan = makeAdminBackup({
      id: "bkp_01jd0000000000000000000009",
      name: "<script>alert(1)</script>",
      server_id: null,
      orphaned: true,
      locked: true,
      origin_server_name: "Altes Hub",
    });
    const queries = serveList([makeAdminBackup(), orphan]);
    const { user, router } = renderApp("/admin/backups");
    const table = await screen.findByRole("table", { name: "Backups" });
    const row = within(table).getByRole("rowheader", { name: /<script>alert\(1\)<\/script>/ })
      .parentElement as HTMLElement;
    expect(row).toHaveTextContent("Altes Hub");
    expect(within(row).getByText("Deleted")).toBeInTheDocument();
    expect(within(row).queryByRole("link", { name: "Altes Hub" })).toBeNull();
    expect(document.querySelector("script")).toBeNull();
    const menu = await openMenu(user, "<script>alert(1)</script>");
    expect(within(menu).getByRole("menuitem", { name: /Delete/ })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    expect(within(menu).getByRole("menuitem", { name: /unlock it first/ })).toBeInTheDocument();
    expect(within(menu).getByRole("menuitem", { name: "Create a server from it" })).toHaveAttribute(
      "href",
      "/admin/servers/new?from_backup=bkp_01jd0000000000000000000009",
    );
    await user.keyboard("{Escape}");
    expect(screen.getByRole("link", { name: "Lobby" })).toHaveAttribute(
      "href",
      `/admin/servers/${SERVER_ID}`,
    );
    const server = screen.getByRole("group", { name: "Server" });
    await user.click(within(server).getByRole("button", { name: "Deleted" }));
    await waitFor(() => expect(router.state.location.search).toEqual({ orphaned: true }));
    await waitFor(() => expect(queries.at(-1)).toContain("orphaned=true"));
    expect(
      within(screen.getByRole("group", { name: "Server" })).getByRole("button", {
        name: "Deleted",
      }),
    ).toHaveAttribute("aria-pressed", "true");
    await user.click(
      within(await screen.findByRole("group", { name: "State" })).getByRole("button", {
        name: "Finished",
      }),
    );
    await waitFor(() => expect(queries.at(-1)).toContain("state=succeeded"));
  });

  // Task: TASK-0290 AC-01, AC-03
  it("shows the summary, sorts by size and expands a row with its details", async () => {
    signIn();
    serveList([
      makeAdminBackup({ id: "bkp_01jd0000000000000000000011", name: "Small", total_bytes: 1024 }),
      makeAdminBackup({
        id: "bkp_01jd0000000000000000000012",
        name: "Big",
        total_bytes: 5 * 1024 ** 3,
        ignored: ["logs/", "*.tmp"],
      }),
      makeAdminBackup({
        id: "bkp_01jd0000000000000000000013",
        name: "Running",
        state: "running",
        total_bytes: null,
        finished_at: null,
      }),
      makeAdminBackup({
        id: "bkp_01jd0000000000000000000014",
        name: "Broken",
        state: "failed",
        total_bytes: null,
        locked: true,
      }),
    ]);
    const { user } = renderApp("/admin/backups");
    const summary = await screen.findByRole("region", { name: "Summary" });
    const value = (key: string) => summary.querySelector(`[data-summary=${key}] dd`)?.textContent;
    expect(value("count")).toBe("4");
    expect(value("active")).toBe("1");
    expect(value("failed")).toBe("1");
    expect(value("locked")).toBe("1");
    const table = screen.getByRole("table", { name: "Backups" });
    const names = () =>
      within(table)
        .getAllByRole("rowheader")
        .map((cell) => cell.querySelector("span")?.textContent);
    const size = within(table).getByRole("button", { name: "Size" });
    await user.click(size);
    expect(size.closest("th")).toHaveAttribute("aria-sort", "ascending");
    expect(names().slice(0, 2)).toEqual(["Small", "Big"]);
    await user.click(size);
    expect(size.closest("th")).toHaveAttribute("aria-sort", "descending");
    expect(names().slice(0, 2)).toEqual(["Big", "Small"]);
    expect(
      within(table).getByRole("button", { name: "Created" }).closest("th"),
    ).not.toHaveAttribute("aria-sort");
    expect(screen.getByText("Sorted by Size, descending.")).toHaveAttribute("role", "status");
    const toggle = within(table).getByRole("button", { name: "Details of Big" });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    const details = document.getElementById(toggle.getAttribute("aria-controls") ?? "");
    expect(details).toBeVisible();
    expect(within(details as HTMLElement).getByText("logs/")).toBeInTheDocument();
    // Raw identifiers only behind the disclosure (TASK-0290 AC-02).
    const technical = within(details as HTMLElement).getByText("Technical details");
    expect(technical.closest("details")).not.toHaveAttribute("open");
    // Task: TASK-0314 AC-03 (one-line rows: a failure is a row flag, its reason in the details)
    expect(table.querySelector("[data-row-flag]")).toHaveTextContent(
      "The details say why it failed.",
    );
  });

  // Task: TASK-0290 AC-03
  it("shows one empty state with and without filters", async () => {
    signIn();
    serveList([]);
    const first = renderApp("/admin/backups");
    expect(await screen.findByText("No backups yet")).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Summary" })).toBeNull();
    first.unmount();
    const { user, router } = renderApp("/admin/backups?state=failed");
    expect(await screen.findByText("No backup matches the filters")).toBeInTheDocument();
    await user.click(screen.getAllByRole("button", { name: "Reset filters" })[0] as HTMLElement);
    await waitFor(() => expect(router.state.location.search).toEqual({}));
  });

  // AC: SPEC-0006 AC-29
  it("refuses force-fail without proof with the catalog message", async () => {
    signIn();
    serveList([makeAdminBackup({ state: "uncertain", snapshot_id: null })]);
    network.use(
      onPost("/api/application/backups/{backup_id}/force-fail", () => problem("backup_busy")),
    );
    const { user } = renderApp("/admin/backups");
    const menu = await openMenu(user, "Before the 1.21 update");
    expect(
      within(menu).getByRole("menuitem", { name: /possible once it has finished or failed/ }),
    ).toHaveAttribute("aria-disabled", "true");
    await user.click(within(menu).getByRole("menuitem", { name: "Mark as failed" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Mark as failed" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "The backup is still in progress or its outcome is not proven yet.",
    );
  });

  // AC: SPEC-0006 AC-29
  it("restores into a server on the same node and maps backup_wrong_node", async () => {
    signIn();
    serveList();
    serveAdminServers([
      makeServer(),
      makeServer({ id: "srv_01jd0000000000000000000002", name: "Survival" }),
    ]);
    const sent: unknown[] = [];
    network.use(
      onPost("/api/application/backups/{backup_id}/restore", async ({ request }) => {
        sent.push(await request.json());
        return problem("backup_wrong_node");
      }),
    );
    const { user } = renderApp("/admin/backups");
    const menu = await openMenu(user, "Before the 1.21 update");
    await user.click(within(menu).getByRole("menuitem", { name: "Restore into a server" }));
    const dialog = await screen.findByRole("dialog", { name: "Restore Before the 1.21 update" });
    await user.selectOptions(await within(dialog).findByLabelText("Server"), "Survival");
    await user.click(
      within(dialog).getByLabelText("I understand that all current files are replaced."),
    );
    await user.click(within(dialog).getByRole("button", { name: "Start the restore" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "The backup can only be restored into a server on the same node.",
    );
    expect(sent).toEqual([{ server_id: "srv_01jd0000000000000000000002", mode: "replace" }]);
  });

  // AC: SPEC-0006 AC-29
  // Task: TASK-0290 AC-03
  // AC: SPEC-0006 AC-30
  it("unlocks an orphaned backup and returns the focus to the row menu", async () => {
    signIn();
    const orphan = makeAdminBackup({ orphaned: true, server_id: null, locked: true });
    serveList([orphan]);
    const sent: unknown[] = [];
    network.use(
      onPatch("/api/application/backups/{backup_id}", async ({ request }) => {
        sent.push(await request.json());
        return json({ ...orphan, locked: false });
      }),
    );
    const { user } = renderApp("/admin/backups");
    const menu = await openMenu(user, "Before the 1.21 update");
    await user.click(within(menu).getByRole("menuitem", { name: "Rename or unlock" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByLabelText("Locked"));
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(sent).toEqual([{ locked: false }]));
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: "Actions for Before the 1.21 update" }),
      ).toHaveFocus(),
    );
  });
});

describe("/admin/backups/targets (AC-29)", () => {
  function serveTargets(targets: BackupTarget[]) {
    network.use(onGet("/api/application/backup-targets", () => json({ data: targets })));
  }

  // AC: SPEC-0006 AC-29
  it("shows kinds, warnings, budgets and never a secret", async () => {
    signIn();
    serveTargets([
      makeBackupTarget(),
      makeBackupTarget({
        id: "bkt_01jd0000000000000000000002",
        name: "Lokal",
        kind: "node_local",
        root: null,
        gateway_url: null,
        protected: false,
        is_default: false,
      }),
      makeBackupTarget({
        id: "bkt_01jd0000000000000000000003",
        name: "S3",
        kind: "gateway_s3",
        root: null,
        allow_private_network: true,
        is_default: false,
        s3: {
          endpoint: "https://s3.example.com",
          region: "eu",
          bucket: "b",
          prefix: "",
          path_style: true,
          access_key_id: "AKIAEXAMPLE",
          has_secret: true,
        },
      }),
    ]);
    const { user } = renderApp("/admin/backups/targets");
    // TASK-0306: one table row per target; warnings and details sit in its expansion.
    const table = await screen.findByRole("table", { name: "Backup targets" });
    const row = (name: string) =>
      within(table)
        .getByRole("rowheader", { name: new RegExp(`^${name}`) })
        .closest("tr") as HTMLElement;
    const details = async (name: string) => {
      const toggle = within(row(name)).getByRole("button", { name: `Details of ${name}` });
      await user.click(toggle);
      expect(toggle).toHaveAttribute("aria-expanded", "true");
      return document.getElementById(toggle.getAttribute("aria-controls") ?? "") as HTMLElement;
    };
    const disk = row("Gateway disk");
    expect(disk).toHaveTextContent("20 GiB of 500 GiB");
    expect(within(disk).getByText("Default")).toBeInTheDocument();
    expect(await details("Gateway disk")).toHaveTextContent("5 % of the file system");
    expect(within(row("Lokal")).getByText("The details hold a warning.")).toBeInTheDocument();
    expect(await details("Lokal")).toHaveTextContent("No protection if the node is compromised");
    const s3 = await details("S3");
    expect(s3).toHaveTextContent("Private network addresses are allowed");
    expect(s3).toHaveTextContent("AKIAEXAMPLE (secret stored)");
  });

  // AC: SPEC-0006 AC-29
  it("creates an S3 target with a write-only secret and maps field errors", async () => {
    signIn();
    serveTargets([]);
    const sent: Schemas["BackupTargetCreate"][] = [];
    network.use(
      onPost("/api/application/backup-targets", async ({ request }) => {
        const body = await request.json();
        sent.push(body);
        return sent.length === 1
          ? problem("validation_failed", {
              errors: [{ pointer: "/s3/bucket", code: "validation_failed" }],
            })
          : json(makeBackupTarget({ name: body.name }), 201);
      }),
    );
    const { user } = renderApp("/admin/backups/targets");
    expect(await screen.findByText("No backup target yet")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Add a target" }));
    const dialog = await screen.findByRole("dialog", { name: "Add a backup target" });
    await user.type(within(dialog).getByLabelText("Name"), "S3 Hetzner");
    await user.selectOptions(within(dialog).getByLabelText("Kind"), "Gateway S3");
    await user.type(within(dialog).getByLabelText("Gateway URL"), "https://gw.example.com");
    await user.type(within(dialog).getByLabelText("Endpoint"), "https://s3.example.com");
    await user.type(within(dialog).getByLabelText("Region"), "fsn1");
    await user.type(within(dialog).getByLabelText("Bucket"), "bad bucket");
    await user.type(within(dialog).getByLabelText("Access key ID"), "AKIA");
    const secret = within(dialog).getByLabelText("Secret access key");
    expect(secret).toHaveAttribute("type", "password");
    await user.type(secret, "EXAMPLE-secret");
    await user.click(within(dialog).getByLabelText("Allow a private network address"));
    expect(dialog).toHaveTextContent("Private network addresses are allowed");
    await user.click(within(dialog).getByRole("button", { name: "Add target" }));
    const bucket = within(dialog).getByLabelText("Bucket");
    await waitFor(() => expect(bucket).toHaveAttribute("aria-invalid", "true"));
    expect(sent[0]).toMatchObject({
      kind: "gateway_s3",
      allow_private_network: true,
      s3: { bucket: "bad bucket", secret_access_key: "EXAMPLE-secret" },
    });
    await user.click(within(dialog).getByRole("button", { name: "Add target" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  // AC: SPEC-0006 AC-29
  it("keeps the stored secret when the field stays empty on edit", async () => {
    signIn();
    const target = makeBackupTarget({
      kind: "gateway_s3",
      root: null,
      s3: {
        endpoint: "https://s3.example.com",
        region: "eu",
        bucket: "b",
        prefix: "",
        path_style: false,
        access_key_id: "AKIA",
        has_secret: true,
      },
    });
    serveTargets([target]);
    const sent: Schemas["BackupTargetUpdate"][] = [];
    network.use(
      onPatch("/api/application/backup-targets/{target_id}", async ({ request }) => {
        sent.push(await request.json());
        return json(target);
      }),
    );
    const { user } = renderApp("/admin/backups/targets");
    await user.click(await screen.findByRole("button", { name: "Edit Gateway disk" }));
    const dialog = await screen.findByRole("dialog", { name: "Edit Gateway disk" });
    expect(within(dialog).getByLabelText("Secret access key")).toHaveValue("");
    expect(within(dialog).getByLabelText("Secret access key")).toHaveAccessibleDescription(
      "A secret is stored and never shown. Leave empty to keep it.",
    );
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.s3).not.toHaveProperty("secret_access_key");
    expect(sent[0]).not.toHaveProperty("kind");
  });

  // AC: SPEC-0006 AC-29
  it("shows a failed test with its code and detail, and refuses deleting a target in use", async () => {
    signIn();
    serveTargets([makeBackupTarget()]);
    network.use(
      onPost("/api/application/backup-targets/{target_id}/test", () =>
        json({
          ok: false,
          error_type: "urn:halvo:problem:backup_target_unavailable",
          detail: "<b>403</b> AccessDenied",
        }),
      ),
      onDelete("/api/application/backup-targets/{target_id}", () =>
        problem("backup_target_in_use"),
      ),
    );
    const { user } = renderApp("/admin/backups/targets");
    // TASK-0306: test and delete sit in the row menu.
    await user.click(await screen.findByRole("button", { name: "More actions for Gateway disk" }));
    await user.click(await screen.findByRole("menuitem", { name: "Test" }));
    expect(
      await screen.findByText(/No backup target is available right now\./),
    ).toBeInTheDocument();
    expect(screen.getByText("(<b>403</b> AccessDenied)")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "More actions for Gateway disk" }));
    await user.click(await screen.findByRole("menuitem", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete target" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "The backup target still holds backups and cannot be deleted.",
    );
  });
});

describe("/admin/backups/suspicious (AC-29, D30, D86)", () => {
  // AC: SPEC-0006 AC-29
  it("renders paths and tags as text, marks reviewed and deletes by ID", async () => {
    signIn();
    const path = makeSuspicious({
      id: 2,
      kind: "path",
      snapshot_id: null,
      path: "brp_x/<img src=x onerror=alert(1)>",
      tags: [],
    });
    const reviews: { id: string; action: string }[] = [];
    network.use(
      onGet("/api/application/backups/suspicious", () =>
        json({ data: [makeSuspicious(), path], next_cursor: null }),
      ),
      onPost(
        "/api/application/backups/suspicious/{suspicious_id}/review",
        async ({ params, request }) => {
          reviews.push({ id: String(params.suspicious_id), action: (await request.json()).action });
          return new Response(null, { status: 200 });
        },
      ),
    );
    const { user } = renderApp("/admin/backups/suspicious");
    const snapshot = await screen.findByRole("article", { name: "Unknown snapshot 9a8b7c6d" });
    expect(within(snapshot).getByText("<img src=x onerror=alert(1)>")).toBeInTheDocument();
    expect(document.querySelector("img")).toBeNull();
    expect(screen.getByText("brp_x/<img src=x onerror=alert(1)>")).toBeInTheDocument();
    await user.click(within(snapshot).getByRole("button", { name: "Mark as reviewed" }));
    await waitFor(() => expect(reviews).toEqual([{ id: "1", action: "reviewed" }]));
    const pathCard = screen.getByRole("article", { name: "Unknown path" });
    await user.click(within(pathCard).getByRole("button", { name: "Delete Unknown path" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("exclusive job");
    await user.click(within(dialog).getByRole("button", { name: "Delete data" }));
    await waitFor(() => expect(reviews.at(-1)).toEqual({ id: "2", action: "delete" }));
  });

  // AC: SPEC-0006 AC-29
  it("shows the empty state", async () => {
    signIn();
    network.use(
      onGet("/api/application/backups/suspicious", () => json({ data: [], next_cursor: null })),
    );
    renderApp("/admin/backups/suspicious");
    expect(
      await screen.findByText("Nothing suspicious was found in the backup repositories."),
    ).toBeInTheDocument();
  });
});

describe("/admin/backups/recovery (AC-29, D88)", () => {
  // AC: SPEC-0006 AC-29
  it("explains missing recovery words", async () => {
    signIn();
    network.use(
      onGet("/api/application/recovery", () =>
        json(
          makeRecoveryStatus({
            configured: false,
            fingerprint: null,
            repositories_without_recovery: 2,
          }),
        ),
      ),
    );
    renderApp("/admin/backups/recovery");
    expect(await screen.findByText("No recovery words are set up")).toBeInTheDocument();
    expect(screen.getByText("halvo recovery init")).toBeInTheDocument();
    expect(screen.getByText("2 repositories have no recovery key yet")).toBeInTheDocument();
  });

  // AC: SPEC-0006 AC-29
  it("shows a running rotation with both fingerprints and which words open each repository", async () => {
    signIn();
    network.use(
      onGet("/api/application/recovery", () =>
        json(makeRecoveryStatus({ rotation: makeRotation() })),
      ),
    );
    renderApp("/admin/backups/recovery");
    const rotation = await screen.findByRole("region", { name: "Rotation of the recovery words" });
    expect(rotation).toHaveTextContent("hrk1-7q3m-x2p9-c4vd");
    expect(rotation).toHaveTextContent("hrk1-b8kd-2mzt-q0wa");
    expect(rotation).toHaveTextContent("Keep the old words until the rotation is done");
    const rows = within(rotation).getAllByRole("row");
    expect(rows[1]).toHaveTextContent("New words only");
    expect(rows[2]).toHaveTextContent("Old and new words");
    expect(rows[3]).toHaveTextContent("Old words only");
    // §3.2 (TASK-0298): steps in words with their place, no raw values.
    expect(rows[2]).toHaveTextContent("New key checked");
    expect(rows[2]).toHaveTextContent("Step 4 of 7");
    expect(rows[3]).toHaveTextContent("Started");
    expect(rotation).not.toHaveTextContent(/\bverified\b/);
  });
});

describe("node page backups (AC-29)", () => {
  // AC: SPEC-0006 AC-29
  it("shows the backups directory and binds the node to a target", async () => {
    signIn();
    serveAdminServers([]);
    network.use(
      onGet("/api/application/nodes/{node_id}", () =>
        json(
          makeResourceNode({
            backups_dir: {
              used_bytes: 10 * 1024 ** 3,
              max_bytes: 100 * 1024 ** 3,
              free_bytes: 90 * 1024 ** 3,
              repository_count: 3,
              quota_enforced: false,
              measured_at: "2026-11-23T09:00:00Z",
            },
          }),
        ),
      ),
      onGet("/api/application/backup-targets", () =>
        json({
          data: [
            makeBackupTarget(),
            makeBackupTarget({
              id: "bkt_01jd0000000000000000000002",
              name: "Lokal",
              kind: "node_local",
              is_default: false,
            }),
          ],
        }),
      ),
    );
    const bound: unknown[] = [];
    network.use(
      onPut("/api/application/nodes/{node_id}/backup-target", async ({ request }) => {
        const body = await request.json();
        bound.push(body);
        return json({ node_id: NODE_ID, target_id: body.target_id });
      }),
    );
    const { user } = renderApp(`/admin/nodes/${NODE_ID}?tab=settings`);
    const section = await screen.findByRole("region", { name: "Backups" });
    expect(section).toHaveTextContent("10 GiB of 100 GiB used, 90 GiB free");
    expect(section).toHaveTextContent(
      "Measured every minute; backups are stopped when it is reached",
    );
    const select = await within(section).findByLabelText("Backup target of this node");
    expect(select).toHaveDisplayValue("Instance default (Gateway disk)");
    await user.selectOptions(select, "Lokal");
    expect(section).toHaveTextContent("No protection if the node is compromised");
    await user.click(within(section).getByRole("button", { name: "Save the target" }));
    await waitFor(() => expect(bound).toEqual([{ target_id: "bkt_01jd0000000000000000000002" }]));
  });
});

describe("admin server page backups (AC-29, D18, D29)", () => {
  function serveAdmin(value: AdminServer) {
    network.use(
      onGet("/api/application/servers/{server_id}", () => json(value)),
      // TASK-0435: the merged server page reads the server and its backups through the client API.
      clientServerFor(value),
      onGet("/api/client/servers/{server_id}/backups", () => json({ data: [] })),
      onGet("/api/application/nodes/{node_id}/allocations", () =>
        json({ data: [], next_cursor: null }),
      ),
    );
    serveEggs([makeEggRecord()]);
  }

  // AC: SPEC-0006 AC-29
  it("deletes with keep backups unchecked and saves the backup limit", async () => {
    signIn();
    const base = makeAdminServer();
    serveAdmin(makeAdminServer({ server: { ...base.server, backup_limit: 3 }, deletion: null }));
    const calls: string[] = [];
    const limits: unknown[] = [];
    network.use(
      onDelete("/api/application/servers/{server_id}", ({ request }) => {
        calls.push(new URL(request.url).search);
        return json({ command_id: "cmd_01jd0000000000000000000011" }, 202);
      }),
      onPatch("/api/application/servers/{server_id}/feature-limits", async ({ request }) => {
        const body = await request.json();
        limits.push(body);
        return json(body);
      }),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/backups`);
    const group = await screen.findByRole("region", { name: "Admin sections" });
    const backups = await within(group).findByRole("region", { name: "Backups" });
    const limit = within(backups).getByRole("spinbutton", { name: "Backup limit" });
    expect(limit).toHaveValue(3);
    await user.clear(limit);
    await user.type(limit, "1001");
    await user.click(within(backups).getByRole("button", { name: "Save the limit" }));
    expect(limit).toHaveAccessibleDescription(/Enter a whole number from 0 to 1,000\./);
    await user.clear(limit);
    await user.type(limit, "0");
    await user.click(within(backups).getByRole("button", { name: "Save the limit" }));
    expect(
      await within(backups).findByText("Backups are now turned off for this server."),
    ).toBeInTheDocument();
    expect(limits).toEqual([{ backup_limit: 0 }]);

    // TASK-0435: deletion is in the settings tab's lifecycle section.
    const tabs = screen.getByRole("navigation", { name: "Server sections" });
    await user.click(within(tabs).getByRole("link", { name: "Settings" }));
    await user.click(screen.getByRole("button", { name: "Delete server" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Delete Lobby?" });
    const keep = within(dialog).getByLabelText("Keep the backups");
    expect(keep).toBeChecked();
    await user.click(keep);
    expect(keep).toHaveAccessibleDescription(
      "All backups of the server are deleted too. This cannot be undone.",
    );
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(calls).toEqual(["?force=false&keep_backups=false"]));
  });
});

describe("/admin/servers/new?from_backup (AC-29, D45)", () => {
  // AC: SPEC-0006 AC-29
  it("pre-fills the form from the description and sends from_backup_id", async () => {
    signIn(makeUser());
    serveEggs([
      makeEggRecord({
        id: TEST_EGG_ID,
        version: 1,
        definition: makeTestEggDefinition(),
        source: null,
      }),
    ]);
    network.use(
      onGet("/api/application/nodes", () => json({ data: [makeNode()], next_cursor: null })),
      onGet("/api/application/backups/{backup_id}/description", () =>
        json({
          format: "halvo.server-description/v1" as const,
          name: "Altes Hub",
          egg_id: TEST_EGG_ID,
          egg_version: 1,
          image_label: "default",
          startup_label: "default",
          variables: [],
          limits: {
            memory_mib: 3072,
            cpu_percent: 150,
            disk_mib: 8192,
            unlimited: { cpu: false, disk: false },
          },
          container_port: 25570,
          allocations: ["203.0.113.5:25565"],
          created_at: "2026-11-01T10:00:00Z",
        }),
      ),
    );
    const sent: Schemas["ServerCreateRequest"][] = [];
    network.use(
      onPost("/api/application/servers", async ({ request }) => {
        sent.push(await request.json());
        return problem("backup_wrong_node");
      }),
    );
    const { user } = renderApp("/admin/servers/new?from_backup=bkp_01jd0000000000000000000009");
    expect(
      await screen.findByRole("heading", { level: 1, name: "Create a server from a backup" }),
    ).toBeInTheDocument();
    expect(await screen.findByLabelText("Name")).toHaveValue("Altes Hub");
    expect(screen.getByLabelText("RAM (container, MiB)")).toHaveValue(3072);
    expect(await screen.findByLabelText("Container port")).toHaveValue(25570);
    expect(screen.getByText("203.0.113.5:25565")).toBeInTheDocument();
    expect(screen.queryByLabelText("Skip the install script")).toBeNull();
    await user.selectOptions(screen.getByLabelText("Node"), "node-1");
    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toMatchObject({
      from_backup_id: "bkp_01jd0000000000000000000009",
      skip_install: false,
    });
    expect(sent[0]).not.toHaveProperty("backup_limit");
    expect(
      await screen.findByText(
        "The backup is stored for another node. Select the node of the backup.",
      ),
    ).toBeInTheDocument();
  });
});
