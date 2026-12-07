// TASK-0456 (SPEC-0015 D38/D39, W6 "Sicherungsseil"): the restore dialog's
// waymark, the preselected safety rope, "what changes" from the node's
// comparison, the two steps while it runs and the way back afterwards.
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import {
  changedRows,
  isFeatureUnavailable,
  ropeFor,
  safetyOutcome,
  spanBetween,
} from "@/features/backups/safety-rope-model";
import { ApiError, type Backup, type Restore, type Schemas, type Server } from "@/lib/api";
import {
  backupId,
  backupStates,
  makeBackup,
  makeBackupTarget,
  makeComparisonResult,
  makeRecoveryStatus,
  makeRestore,
} from "@/mocks/backup-fixtures";
import { makeServer, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

type BackupComparison = Schemas["BackupComparison"];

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
const player = makeUser({
  id: "usr_01jd0000000000000000000002",
  username: "player",
  root_admin: false,
});

function serve({
  backups = [makeBackup()],
  server = {},
}: {
  backups?: Backup[];
  server?: Partial<Server>;
} = {}) {
  network.use(
    onGet("/api/client/servers/{server_id}", () =>
      json(makeServer({ backup_limit: 10, effective_permissions: ALL, ...server })),
    ),
    onGet("/api/client/servers/{server_id}/backups", () => json({ data: backups })),
    onGet("/api/application/backup-targets", () => json({ data: [makeBackupTarget()] })),
    onGet("/api/application/recovery", () => json(makeRecoveryStatus())),
  );
}

function comparison(overrides: Partial<BackupComparison> = {}): BackupComparison {
  return {
    id: "bcm_01jd0000000000000000000001",
    backup_id: backupId(1),
    state: "succeeded",
    error_type: null,
    created_at: "2026-11-23T10:00:00Z",
    finished_at: "2026-11-23T10:00:04Z",
    result: makeComparisonResult(),
    ...overrides,
  };
}

async function openDialog(user: { click: (element: Element) => Promise<void> }) {
  await user.click(await screen.findByRole("button", { name: "Restore Before the 1.21 update" }));
  return screen.findByRole("dialog", { name: "Restore this backup?" });
}

afterEach(() => {
  window.localStorage.clear();
});

describe("restore dialog with the safety rope (TASK-0456)", () => {
  // Task: TASK-0456 AC-01
  it("shows the waymark, preselects the rope and restores with a safety backup", async () => {
    signIn();
    serve({ backups: backupStates(), server: { runtime_state: "running" } });
    const sent: unknown[] = [];
    network.use(
      onPost(
        "/api/client/servers/{server_id}/backups/{backup_id}/restore-with-backup",
        async ({ request }) => {
          sent.push(await request.json());
          const pre = makeBackup({
            id: backupId(9),
            state: "pending",
            pre_restore_of: backupId(1),
          });
          return json({ pre_backup: pre, restore: makeRestore({ pre_backup_id: pre.id }) }, 202);
        },
      ),
    );
    const { user } = renderApp(PAGE);
    const dialog = await openDialog(user);
    const route = within(dialog).getByRole("list", { name: "From now back to the waymark" });
    expect(within(route).getByRole("heading", { name: "Now" })).toBeInTheDocument();
    expect(within(route).getByRole("heading", { name: "Before the 1.21 update" })).toBeVisible();
    expect(route).toHaveTextContent("1 GiB");
    expect(route).toHaveTextContent("running");
    const rope = within(dialog).getByLabelText("Back up the current state first");
    expect(rope).toBeChecked();
    // Six of the seed's backups count toward the limit of ten.
    expect(rope).toHaveAccessibleDescription(/Afterwards 7 of 10 backups are used\./);
    expect(within(dialog).getByLabelText("Merge")).toHaveFocus();
    await user.click(within(dialog).getByRole("button", { name: "Back up, then merge files" }));
    await waitFor(() => expect(sent).toEqual([{ mode: "merge" }]));
    expect(
      await screen.findByText(
        "The current state is being backed up; then “Before the 1.21 update” is restored.",
      ),
    ).toBeInTheDocument();
  });

  // Task: TASK-0456 AC-01
  it("without the rope the action is the destructive plain restore", async () => {
    signIn();
    serve();
    const { user } = renderApp(PAGE);
    const dialog = await openDialog(user);
    await user.click(within(dialog).getByLabelText("Back up the current state first"));
    expect(
      within(dialog).getByLabelText("Back up the current state first"),
    ).toHaveAccessibleDescription("Without a backup, the current state cannot be brought back.");
    expect(
      within(dialog).getByRole("button", { name: "Merge files without a backup" }),
    ).toHaveClass("text-destructive");
  });

  // Task: TASK-0456 AC-01
  it("asks the node what changes when the disclosure opens, then lists it by mode", async () => {
    signIn();
    serve();
    let polls = 0;
    let started = 0;
    network.use(
      onGet("/api/client/servers/{server_id}/backups/{backup_id}/comparison", () => {
        if (started === 0) return problem("not_found");
        polls += 1;
        return json(polls < 2 ? comparison({ state: "pending", result: null }) : comparison());
      }),
      onPost("/api/client/servers/{server_id}/backups/{backup_id}/comparison", () => {
        started += 1;
        return json(comparison({ state: "pending", result: null, finished_at: null }), 202);
      }),
    );
    const { user } = renderApp(PAGE);
    const dialog = await openDialog(user);
    // Nothing is asked before the person opens the disclosure (rate limit, node work).
    expect(started).toBe(0);
    await user.click(within(dialog).getByText("What changes"));
    expect(
      await within(dialog).findByText("The node is comparing the backup with the current files…"),
    ).toBeInTheDocument();
    const list = await within(dialog).findByRole(
      "list",
      { name: "Changes by folder and plugin" },
      { timeout: 5_000 },
    );
    expect(started).toBe(1);
    const rows = within(list).getAllByRole("listitem");
    // Largest change first; rows without a difference are left out.
    expect(rows[0]).toHaveTextContent("world/");
    expect(rows[0]).toHaveTextContent("1,204 changed");
    expect(rows[0]).toHaveTextContent("10 come back");
    expect(rows[0]).toHaveTextContent("24 newer files stay");
    expect(list).not.toHaveTextContent("eula.txt");
    expect(list).toHaveTextContent("EssentialsX.jar");
    expect(list).toHaveTextContent("Geyser-Spigot.jar");
    expect(list).toHaveTextContent("stays (added later)");
    // In replace mode the files added later are removed.
    await user.click(within(dialog).getByLabelText("Replace"));
    expect(rows[0]).toHaveTextContent("24 are removed");
    expect(list).toHaveTextContent("is removed (added later)");
    expect(dialog).toHaveTextContent("Compared by size and modification time, not by content.");
  });

  // Task: TASK-0456 AC-01
  it("says when the comparison covers only part of the tree", async () => {
    signIn();
    serve();
    network.use(
      onGet("/api/client/servers/{server_id}/backups/{backup_id}/comparison", () =>
        json(comparison({ result: makeComparisonResult({ complete: false }) })),
      ),
    );
    const { user } = renderApp(PAGE);
    const dialog = await openDialog(user);
    await user.click(within(dialog).getByText("What changes"));
    expect(await within(dialog).findByText(/The comparison stopped early/)).toBeInTheDocument();
  });

  // Task: TASK-0456 AC-01
  it("explains a failed comparison and compares again", async () => {
    signIn();
    serve();
    let started = 0;
    network.use(
      onGet("/api/client/servers/{server_id}/backups/{backup_id}/comparison", () =>
        json(
          started > 0
            ? comparison()
            : comparison({
                state: "failed",
                error_type: "urn:halvo:problem:node_offline",
                result: null,
              }),
        ),
      ),
      onPost("/api/client/servers/{server_id}/backups/{backup_id}/comparison", () => {
        started += 1;
        return json(comparison({ state: "pending", result: null }), 202);
      }),
    );
    const { user } = renderApp(PAGE);
    const dialog = await openDialog(user);
    await user.click(within(dialog).getByText("What changes"));
    expect(await within(dialog).findByText(/The comparison failed\./)).toHaveTextContent(
      "The node is offline.",
    );
    await user.click(within(dialog).getByRole("button", { name: "Compare again" }));
    expect(
      await within(dialog).findByRole(
        "list",
        { name: "Changes by folder and plugin" },
        { timeout: 5_000 },
      ),
    ).toBeInTheDocument();
    expect(started).toBe(1);
  });

  // Task: TASK-0456 AC-01b
  it.each([
    ["a persisted failed comparison", "persisted"],
    ["a refused start (503)", "refused"],
  ] as const)("a node too old for the comparison: %s; the restore still works", async (_, how) => {
    signIn();
    serve();
    const sent: unknown[] = [];
    network.use(
      onGet("/api/client/servers/{server_id}/backups/{backup_id}/comparison", () =>
        how === "persisted"
          ? json(
              comparison({
                state: "failed",
                error_type: "urn:halvo:problem:feature_unavailable",
                result: null,
              }),
            )
          : problem("not_found"),
      ),
      onPost("/api/client/servers/{server_id}/backups/{backup_id}/comparison", () =>
        problem("feature_unavailable"),
      ),
      onPost(
        "/api/client/servers/{server_id}/backups/{backup_id}/restore-with-backup",
        async ({ request }) => {
          sent.push(await request.json());
          return json({ pre_backup: makeBackup({ id: backupId(9) }), restore: makeRestore() }, 202);
        },
      ),
    );
    const { user } = renderApp(PAGE);
    const dialog = await openDialog(user);
    await user.click(within(dialog).getByText("What changes"));
    const hint = await within(dialog).findByText(/This node cannot compare backups yet\./);
    expect(hint).toHaveTextContent("The restore works all the same");
    expect(within(dialog).queryByRole("alert")).toBeNull();
    await user.click(within(dialog).getByRole("button", { name: "Back up, then merge files" }));
    await waitFor(() => expect(sent).toEqual([{ mode: "merge" }]));
  });

  // Task: TASK-0456 AC-02
  it("without create permission the rope is unavailable with the reason", async () => {
    signIn(player);
    serve({
      server: {
        effective_permissions: [
          "server.details.read",
          "server.backups.read",
          "server.backups.restore",
        ],
      },
    });
    const { user } = renderApp(PAGE);
    const dialog = await openDialog(user);
    const rope = within(dialog).getByLabelText("Back up the current state first");
    expect(rope).not.toBeChecked();
    expect(rope).toBeDisabled();
    expect(rope).toHaveAccessibleDescription(
      "You cannot create backups of this server, so the current state cannot be backed up first.",
    );
    expect(
      within(dialog).getByRole("button", { name: "Merge files without a backup" }),
    ).toBeInTheDocument();
  });

  // Task: TASK-0456 AC-02
  it("with every backup slot used the rope offers the way to free one", async () => {
    signIn();
    serve({ backups: backupStates(), server: { backup_limit: 6 } });
    const { user } = renderApp(PAGE);
    const trigger = await screen.findByRole("button", { name: "Restore Before the 1.21 update" });
    const dialog = await openDialog(user);
    const rope = within(dialog).getByLabelText("Back up the current state first");
    expect(rope).toBeDisabled();
    expect(rope).toHaveAccessibleDescription(
      /All 6 backups are used\. Delete a backup that is not locked/,
    );
    await user.click(within(dialog).getByRole("button", { name: "Manage backups" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await waitFor(() => expect(trigger).toHaveFocus());
  });

  // Task: TASK-0456 AC-01
  it("shows both steps while a safety restore runs", async () => {
    signIn();
    serve({
      server: {
        restore_state: "pending",
        restore_result: makeRestore({ pre_backup_id: backupId(9) }),
      },
    });
    renderApp(PAGE);
    expect(await screen.findByText(/Backing up the current state…/)).toHaveTextContent(
      "(in progress)",
    );
    expect(screen.getByText(/Restore the backup/)).toHaveTextContent("(waiting)");
  });

  // Task: TASK-0456 AC-01
  it("afterwards offers the way back to the pre-backup, tagged in the list", async () => {
    signIn();
    const pre = makeBackup({
      id: backupId(9),
      name: "Before restore 2026-11-23T10:00:00Z",
      created_at: "2026-11-23T10:00:00Z",
      pre_restore_of: backupId(1),
    });
    serve({
      backups: [pre, makeBackup()],
      server: {
        restore_result: makeRestore({ state: "succeeded", pre_backup_id: pre.id }),
      },
    });
    const { user } = renderApp(PAGE);
    const notice = await screen.findByText(/has the state of .* again/);
    expect(notice).toHaveTextContent("Lobby has the state of");
    const row = (await screen.findAllByRole("row")).find((candidate) =>
      candidate.textContent?.includes("Before restore 2026"),
    );
    expect(row).toHaveTextContent("Before restore");
    expect(within(row as HTMLElement).getByText("Before restore")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: /^Back to the state of / }));
    const dialog = await screen.findByRole("dialog", {
      name: "Restore this backup?",
    });
    expect(within(dialog).getByRole("heading", { name: pre.name })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await user.click(screen.getByRole("button", { name: "Dismiss" }));
    expect(screen.queryByText(/has the state of .* again/)).toBeNull();
  });

  // Task: TASK-0456 AC-01
  it("explains that nothing was restored when the pre-backup failed", async () => {
    signIn();
    const pre = makeBackup({
      id: backupId(9),
      state: "failed",
      error_type: "urn:halvo:problem:backup_storage_limit",
      pre_restore_of: backupId(1),
    });
    serve({
      backups: [pre, makeBackup()],
      server: {
        restore_result: makeRestore({
          state: "failed",
          error_type: "urn:halvo:problem:backup_storage_limit",
          pre_backup_id: pre.id,
        }),
      },
    });
    renderApp(PAGE);
    expect(await screen.findByText("Nothing was restored")).toBeInTheDocument();
    expect(screen.getByText(/The backup before it failed\./)).toHaveTextContent(
      "The files of the server are unchanged.",
    );
  });
});

describe("review fixes of c1ddbfce (TASK-0456)", () => {
  // Task: TASK-0456 AC-01
  it("B1: a quota change after choosing the rope blocks the submit instead of restoring without it", async () => {
    signIn();
    // A running backup keeps the list polling; the limit leaves one slot.
    const backups: Backup[] = [
      makeBackup(),
      makeBackup({ id: backupId(2), name: "Running", state: "running", total_bytes: null }),
    ];
    serve({ backups, server: { backup_limit: 3 } });
    const sent: string[] = [];
    network.use(
      onGet("/api/client/servers/{server_id}/backups", () => json({ data: backups })),
      onPost("/api/client/servers/{server_id}/backups/{backup_id}/restore", async ({ request }) => {
        sent.push(`restore ${JSON.stringify(await request.json())}`);
        return json(makeRestore({ state: "pending" }), 202);
      }),
      onPost("/api/client/servers/{server_id}/backups/{backup_id}/restore-with-backup", () => {
        sent.push("restore-with-backup");
        return problem("backup_limit_reached");
      }),
    );
    const { user } = renderApp(PAGE);
    const dialog = await openDialog(user);
    await user.click(within(dialog).getByLabelText("Replace"));
    await user.click(
      within(dialog).getByLabelText("I understand that all current files are replaced."),
    );
    // Another tab fills the last slot; the next list poll shows it.
    backups.push(makeBackup({ id: backupId(3), name: "From another tab" }));
    const rope = within(dialog).getByLabelText("Back up the current state first");
    await waitFor(() => expect(rope).toBeDisabled(), { timeout: 5_000 });
    // The person's choice stays: the action still says it backs up first, and is refused here.
    await user.click(
      within(dialog).getByRole("button", { name: "Back up, then replace all files" }),
    );
    expect(within(dialog).getByRole("alert")).toHaveTextContent(
      "The current state can no longer be backed up first.",
    );
    expect(sent).toEqual([]);
    // Only the explicit choice continues without a backup, and asks for the confirmation again.
    await user.click(within(dialog).getByRole("button", { name: "Continue without a backup" }));
    const confirm = within(dialog).getByLabelText(
      "I understand that all current files are replaced.",
    );
    expect(confirm).not.toBeChecked();
    await user.click(confirm);
    await user.click(
      within(dialog).getByRole("button", { name: "Replace all files without a backup" }),
    );
    await waitFor(() => expect(sent).toEqual(['restore {"mode":"replace"}']));
  });

  // Task: TASK-0456 AC-01
  it("B2: no second restore dialog of the server submits while one start is in flight", async () => {
    signIn();
    serve({ backups: [makeBackup(), makeBackup({ id: backupId(2), name: "Second" })] });
    const sent: string[] = [];
    let release: () => void = () => {};
    const held = new Promise<void>((resolve) => {
      release = resolve;
    });
    network.use(
      onPost(
        "/api/client/servers/{server_id}/backups/{backup_id}/restore-with-backup",
        async ({ params }) => {
          sent.push(String(params.backup_id));
          await held;
          return json({ pre_backup: makeBackup({ id: backupId(9) }), restore: makeRestore() }, 202);
        },
      ),
    );
    const { user } = renderApp(PAGE);
    const first = await openDialog(user);
    await user.click(within(first).getByRole("button", { name: "Back up, then merge files" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await user.click(await screen.findByRole("button", { name: "Restore Second" }));
    const second = await screen.findByRole("dialog", { name: "Restore this backup?" });
    await user.click(within(second).getByRole("button", { name: "Back up, then merge files" }));
    expect(await within(second).findByRole("alert")).toHaveTextContent(
      "A restore of this server is being started.",
    );
    expect(sent).toEqual([backupId(1)]);
    release();
  });

  // Task: TASK-0456 AC-03
  it("B4: starting the way back moves focus to the page's status line", async () => {
    signIn();
    const pre = makeBackup({
      id: backupId(9),
      name: "Before restore 2026-11-23T10:00:00Z",
      pre_restore_of: backupId(1),
    });
    let restoring = false;
    const done = makeRestore({ state: "succeeded", pre_backup_id: pre.id });
    network.use(
      onGet("/api/client/servers/{server_id}", () =>
        json(
          makeServer({
            backup_limit: 10,
            effective_permissions: ALL,
            restore_state: restoring ? "pending" : null,
            restore_result: restoring
              ? makeRestore({
                  id: "rst_01jd0000000000000000000003",
                  state: "pending",
                  pre_backup_id: backupId(8),
                })
              : done,
          }),
        ),
      ),
      onGet("/api/client/servers/{server_id}/backups", () => json({ data: [pre, makeBackup()] })),
      onGet("/api/application/backup-targets", () => json({ data: [makeBackupTarget()] })),
      onGet("/api/application/recovery", () => json(makeRecoveryStatus())),
      onPost("/api/client/servers/{server_id}/backups/{backup_id}/restore-with-backup", () => {
        restoring = true;
        return json({ pre_backup: makeBackup({ id: backupId(8) }), restore: makeRestore() }, 202);
      }),
    );
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: /^Back to the state of / }));
    const dialog = await screen.findByRole("dialog", { name: "Restore this backup?" });
    await user.click(within(dialog).getByRole("button", { name: "Back up, then merge files" }));
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: /^Back to the state of / })).toBeNull(),
    );
    const status = document.querySelector<HTMLElement>("[data-restore-status]");
    await waitFor(() => expect(status).toHaveFocus());
    expect(status).toHaveTextContent("The current state is being backed up");
  });

  // Task: TASK-0456 AC-02
  it("S1: the panel's 409 backup_limit_reached offers to manage backups and keeps the choice", async () => {
    signIn();
    serve();
    network.use(
      onPost("/api/client/servers/{server_id}/backups/{backup_id}/restore-with-backup", () =>
        problem("backup_limit_reached"),
      ),
    );
    const { user } = renderApp(PAGE);
    const dialog = await openDialog(user);
    await user.click(within(dialog).getByRole("button", { name: "Back up, then merge files" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(/backup limit/);
    expect(within(dialog).getByRole("button", { name: "Manage backups" })).toBeInTheDocument();
    expect(
      within(dialog).getByRole("button", { name: "Continue without a backup" }),
    ).toBeInTheDocument();
    expect(
      within(dialog).getByRole("button", { name: "Back up, then merge files" }),
    ).toBeInTheDocument();
  });

  // Task: TASK-0456 AC-01
  it("S2: zero differences do not claim identical files", async () => {
    signIn();
    serve();
    const zero = makeComparisonResult({
      changed: 0,
      type_changed: 0,
      only_in_backup: 0,
      only_in_current: 0,
      top_level: [],
      jars_changed: [],
      jars_only_in_backup: [],
      jars_only_in_current: [],
    });
    network.use(
      onGet("/api/client/servers/{server_id}/backups/{backup_id}/comparison", () =>
        json(comparison({ result: zero })),
      ),
    );
    const { user } = renderApp(PAGE);
    const dialog = await openDialog(user);
    await user.click(within(dialog).getByText("What changes"));
    const text = await within(dialog).findByText(/No differences/);
    expect(text).toHaveTextContent(
      "No differences in type, size or modification time found. The contents were not compared.",
    );
    expect(dialog).not.toHaveTextContent("match the backup");
  });

  // Task: TASK-0456 AC-03
  it("S3: the changing restore progress is not inside an assertive alert", async () => {
    signIn();
    serve({
      server: {
        restore_state: "running",
        restore_progress: {
          operation_id: "rst_01jd0000000000000000000001",
          bytes_done: 100,
          bytes_total: 400,
          permille: 250,
          updated_at: "2026-11-23T10:00:00Z",
        },
        restore_result: makeRestore({ state: "running", pre_backup_id: backupId(9) }),
      },
    });
    renderApp(PAGE);
    const bar = await screen.findByRole("progressbar", { name: "Restore progress" });
    expect(bar.closest('[role="alert"]')).toBeNull();
    expect(bar.closest("[aria-live]")).toBeNull();
    expect(bar.closest('[role="status"]')).toBeNull();
    expect(
      screen
        .getAllByRole("status")
        .some((node) => node.textContent === "A backup is being restored"),
    ).toBe(true);
  });
});

describe("safety rope rules (TASK-0456)", () => {
  const server = { backup_limit: 10, restore_state: null } as const;

  // Task: TASK-0456 AC-02
  it("offers the rope only with create permission, a free slot and no failed restore", () => {
    const backups = [makeBackup(), makeBackup({ id: backupId(2), state: "failed" })];
    expect(ropeFor(server, backups, true)).toEqual({
      kind: "available",
      usedAfter: 2,
      limit: 10,
      estimate: 1_073_741_824,
    });
    expect(ropeFor(server, backups, false)).toEqual({ kind: "no-permission" });
    expect(ropeFor({ ...server, backup_limit: 1 }, backups, true)).toEqual({
      kind: "full",
      limit: 1,
    });
    expect(ropeFor({ ...server, backup_limit: 0 }, backups, true)).toEqual({ kind: "off" });
    expect(ropeFor({ ...server, restore_state: "failed" }, backups, true)).toEqual({
      kind: "recovering",
    });
  });

  it("treats both forms of an old node as feature_unavailable", () => {
    expect(
      isFeatureUnavailable(
        { state: "failed", error_type: "urn:halvo:problem:feature_unavailable" },
        undefined,
      ),
    ).toBe(true);
    expect(
      isFeatureUnavailable(
        null,
        new ApiError(503, {
          type: "urn:halvo:problem:feature_unavailable",
          title: "Feature unavailable",
          status: 503,
          code: "feature_unavailable",
        }),
      ),
    ).toBe(true);
    expect(
      isFeatureUnavailable(
        { state: "failed", error_type: "urn:halvo:problem:internal" },
        undefined,
      ),
    ).toBe(false);
  });

  it("orders the changed rows and measures the rope", () => {
    expect(changedRows(makeComparisonResult()).map((row) => row.name)).toEqual([
      "world",
      "logs",
      "plugins",
      "server.properties",
    ]);
    const day = 86_400_000;
    expect(spanBetween(0, 12 * day + 5)).toEqual({ value: 12, unit: "day" });
    expect(spanBetween(0, 3 * 3_600_000)).toEqual({ value: 3, unit: "hour" });
    expect(spanBetween(10, 0)).toEqual({ value: 0, unit: "minute" });
  });

  it("derives the outcome of a safety restore", () => {
    const pre = makeBackup({ id: backupId(9), pre_restore_of: backupId(1) });
    const restored = makeRestore({ state: "succeeded", pre_backup_id: pre.id });
    const base = { restore_state: null, restore_result: restored };
    expect(safetyOutcome(base, [pre, makeBackup()])).toMatchObject({ kind: "restored", pre });
    expect(safetyOutcome({ ...base, restore_state: "running" }, [pre])).toEqual({ kind: "none" });
    expect(safetyOutcome(base, [])).toEqual({ kind: "none" });
    const plain: Restore = makeRestore({ state: "succeeded", pre_backup_id: null });
    expect(safetyOutcome({ ...base, restore_result: plain }, [pre])).toEqual({ kind: "none" });
    expect(
      safetyOutcome(
        { ...base, restore_result: makeRestore({ state: "failed", pre_backup_id: pre.id }) },
        [],
      ),
    ).toMatchObject({ kind: "not-restored", pre: undefined });
  });
});
