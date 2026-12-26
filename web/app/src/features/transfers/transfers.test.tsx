// SPEC-0011 AC-07 (TASK-0109 AC-1, AC-2, negative case 1): the transfer
// section of the admin server page (start dialog with the node-local
// repository warning, progress, cancel disabled with its reason once
// committing, revert in commit_failed), the transfer list and a batch with
// batch cancel.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Schemas } from "@/lib/api";
import { makeAdminServer, makeAllocation, makeNode } from "@/mocks/fixtures";
import { json, onGet, onPost, problem, type RequestBody } from "@/mocks/http";
import { clientServerFor } from "@/mocks/merged-server-page";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

type Transfer = Schemas["Transfer"];
type StartBody = RequestBody<"/api/application/servers/{server_id}/transfer", "post">;

const SERVER_ID = "srv_01jd0000000000000000000001";
// TASK-0435: the lifecycle section is on the merged server page's settings tab.
const PATH = `/servers/${SERVER_ID}/settings`;
const NODE_1 = "node_01jd0000000000000000000001";
const NODE_3 = "node_01jd0000000000000000000003";
const BATCH_ID = "tfb_01jd0000000000000000000001";

function makeTransfer(overrides: Partial<Transfer> = {}): Transfer {
  return {
    id: "trf_01jd0000000000000000000001",
    server_id: SERVER_ID,
    source_node_id: NODE_1,
    target_node_id: NODE_3,
    state: "streaming",
    phase: "streaming",
    attempt: 1,
    error_code: null,
    bytes_total: 4 * 1024 ** 3,
    bytes_done: 1024 ** 3,
    skipped_special_files: 0,
    skipped_symlinks: 0,
    take_node_local_repository: false,
    start_on_completion: false,
    batch_id: null,
    requested_by: "usr_01jd0000000000000000000001",
    created_at: "2026-11-25T08:00:00Z",
    started_at: "2026-11-25T08:00:05Z",
    finished_at: null,
    ...overrides,
  };
}

function serveNodes() {
  network.use(
    // The other sections of the admin server page (allocations, startup editor).
    onGet("/api/application/nodes/{node_id}/allocations", () =>
      json({ data: [], next_cursor: null }),
    ),
    onGet("/api/application/eggs", () => json({ data: [], next_cursor: null })),
    onGet("/api/application/eggs/{egg_id}", () => problem("not_found")),
    onGet("/api/application/nodes", () =>
      json({
        data: [
          makeNode(),
          makeNode({ id: "node_01jd0000000000000000000002", name: "node-2", status: "offline" }),
          makeNode({ id: NODE_3, name: "Rechenzentrum-Helsinki" }),
        ],
        next_cursor: null,
      }),
    ),
  );
}

function serveServer(transfer: Transfer | null) {
  network.use(
    onGet("/api/application/servers/{server_id}", () =>
      json(
        makeAdminServer({
          server: {
            ...makeAdminServer().server,
            transferring:
              transfer !== null &&
              !["done", "failed", "canceled", "reverted"].includes(transfer.state),
          },
        }),
      ),
    ),
    onGet("/api/application/servers/{server_id}/transfer", () =>
      transfer === null ? problem("not_found") : json(transfer),
    ),
    clientServerFor(
      makeAdminServer({
        server: {
          ...makeAdminServer().server,
          transferring:
            transfer !== null &&
            !["done", "failed", "canceled", "reverted"].includes(transfer.state),
        },
      }),
    ),
  );
  serveNodes();
}

describe("admin server transfer section", () => {
  // AC: SPEC-0011 AC-07
  it("starts a transfer with automatic allocations and warns about node-local backups", async () => {
    signIn();
    serveServer(null);
    const bodies: StartBody[] = [];
    network.use(
      onPost("/api/application/servers/{server_id}/transfer", async ({ request }) => {
        bodies.push(await request.json());
        return json(
          makeTransfer({
            state: "pending",
            phase: null,
            attempt: 0,
            bytes_total: 0,
            bytes_done: 0,
            started_at: null,
          }),
          202,
        );
      }),
    );
    const { user } = renderApp(PATH);
    const section = await screen.findByRole("region", { name: "Transfer" });
    expect(
      await within(section).findByText("This server was never moved to another node."),
    ).toBeVisible();
    await user.click(within(section).getByRole("button", { name: "Move to another node" }));
    const dialog = await screen.findByRole("dialog", { name: "Move Lobby to another node" });

    // The offline node is listed but cannot be chosen; the server's own node is not listed.
    const target = within(dialog).getByRole("combobox", { name: "Target node" });
    // Task: TASK-0311 AC-02
    // The sheet opens with focus in its first field, like the other form sheets.
    await waitFor(() => expect(target).toHaveFocus());
    expect(within(target).getByRole("option", { name: "node-2 (offline)" })).toBeDisabled();
    expect(within(target).queryByRole("option", { name: "node-1" })).toBeNull();

    // Submitting without a target focuses the select.
    await user.click(within(dialog).getByRole("button", { name: "Start transfer" }));
    expect(target).toHaveFocus();
    expect(dialog).toHaveTextContent("Choose the node to move the server to.");

    await user.selectOptions(target, NODE_3);
    // Without the repository, the deletion warning is shown (D7, D26).
    expect(dialog.querySelector("[data-warning=node-local-deleted]")).toHaveTextContent(
      "Node-local backups will be deleted",
    );
    await user.click(
      within(dialog).getByRole("checkbox", { name: "Move the node-local backups along" }),
    );
    expect(dialog.querySelector("[data-warning=node-local-deleted]")).toBeNull();
    await user.click(
      within(dialog).getByRole("checkbox", {
        name: "Start the server on the target node when the transfer succeeded",
      }),
    );
    await user.type(
      within(dialog).getByRole("textbox", { name: "Lowest port (optional)" }),
      "25565",
    );
    await user.click(within(dialog).getByRole("button", { name: "Start transfer" }));

    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({
      target_node_id: NODE_3,
      allocations: {
        auto: { ip: null, port_start: 25565, port_end: null, dedicated_ip: false, count: 1 },
      },
      take_node_local_repository: true,
      start_on_completion: true,
    });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(await within(section).findByText("The transfer was started.")).toBeVisible();
  });

  // AC: SPEC-0011 AC-07
  it("sends chosen allocations and shows the panel's refusal in the dialog", async () => {
    signIn();
    serveServer(null);
    const bodies: StartBody[] = [];
    network.use(
      onGet("/api/application/nodes/{node_id}/allocations", () =>
        json({
          data: [
            makeAllocation({
              id: "alloc_01jd0000000000000000000020",
              node_id: NODE_3,
              ip: "198.51.100.7",
              port: 25565,
              alias: null,
            }),
            makeAllocation({
              id: "alloc_01jd0000000000000000000021",
              node_id: NODE_3,
              ip: "198.51.100.7",
              port: 25566,
              alias: null,
            }),
          ],
          next_cursor: null,
        }),
      ),
      onPost("/api/application/servers/{server_id}/transfer", async ({ request }) => {
        bodies.push(await request.json());
        return problem("server_busy");
      }),
    );
    const { user } = renderApp(PATH);
    const section = await screen.findByRole("region", { name: "Transfer" });
    await user.click(await within(section).findByRole("button", { name: "Move to another node" }));
    const dialog = await screen.findByRole("dialog");
    await user.selectOptions(within(dialog).getByRole("combobox", { name: "Target node" }), NODE_3);
    await user.click(
      within(dialog).getByRole("radio", { name: "Choose free allocations of the target node" }),
    );
    await user.click(await within(dialog).findByRole("checkbox", { name: "198.51.100.7:25565" }));
    await user.click(within(dialog).getByRole("checkbox", { name: "198.51.100.7:25566" }));
    await user.click(within(dialog).getByRole("radio", { name: "Primary: 198.51.100.7:25566" }));
    await user.click(within(dialog).getByRole("button", { name: "Start transfer" }));
    await waitFor(() =>
      expect(within(dialog).getByRole("alert")).toHaveTextContent(
        "A backup, restore, prune or backup download of the server is running.",
      ),
    );
    expect(bodies[0]?.allocations).toEqual({
      primary_id: "alloc_01jd0000000000000000000021",
      additional_ids: ["alloc_01jd0000000000000000000020"],
    });
  });

  // AC: SPEC-0011 AC-07
  it("shows progress and cancels a streaming transfer after a confirmation", async () => {
    signIn();
    serveServer(makeTransfer());
    let cancels = 0;
    network.use(
      onPost("/api/application/servers/{server_id}/transfer/cancel", () => {
        cancels += 1;
        return json(makeTransfer({ state: "canceling" }), 202);
      }),
    );
    const { user } = renderApp(PATH);
    const section = await screen.findByRole("region", { name: "Transfer" });
    expect(await within(section).findByText("1 GiB of 4 GiB copied")).toBeVisible();
    expect(within(section).getByRole("progressbar", { name: "Transfer progress" })).toHaveAttribute(
      "value",
      "250",
    );
    expect(section).toHaveTextContent("StepThe source node is sending the data.");
    expect(document.querySelector("[data-badge=transferring]")).toHaveTextContent(
      "Moving to another node",
    );
    // No second transfer while one runs.
    expect(within(section).queryByRole("button", { name: "Move to another node" })).toBeNull();
    await user.click(within(section).getByRole("button", { name: "Cancel transfer" }));
    const dialog = await screen.findByRole("alertdialog", {
      name: "Cancel the transfer of Lobby?",
    });
    expect(dialog).toHaveTextContent("the server stays stopped on its current node");
    expect(within(dialog).getByRole("button", { name: "Keep running" })).toBeVisible();
    expect(within(dialog).queryByRole("button", { name: "Cancel" })).toBeNull();
    await user.click(within(dialog).getByRole("button", { name: "Cancel transfer" }));
    await waitFor(() => expect(cancels).toBe(1));
    expect(await within(section).findByText("The transfer is being canceled.")).toBeVisible();
  });

  // AC: SPEC-0011 AC-07
  it("disables cancel with the reason once committing (negative case 1)", async () => {
    signIn();
    serveServer(
      makeTransfer({ state: "committing", phase: "publishing", bytes_done: 4 * 1024 ** 3 }),
    );
    renderApp(PATH);
    const section = await screen.findByRole("region", { name: "Transfer" });
    const cancel = await within(section).findByRole("button", { name: "Cancel transfer" });
    expect(cancel).toBeDisabled();
    expect(cancel).toHaveAccessibleDescription(
      /The commit on the target node has started, so the transfer can no longer be canceled\./,
    );
    expect(within(section).queryByRole("button", { name: "Revert to the source node" })).toBeNull();
  });

  it("says that the permission is missing, without a retry (403)", async () => {
    signIn();
    serveServer(null);
    network.use(onGet("/api/application/servers/{server_id}/transfer", () => problem("forbidden")));
    renderApp(PATH);
    const section = await screen.findByRole("region", { name: "Transfer" });
    expect(
      await within(section).findByText(
        "You do not have permission to see the transfers of this server.",
      ),
    ).toBeInTheDocument();
    expect(within(section).queryByRole("button", { name: "Try again" })).toBeNull();
    expect(within(section).queryByRole("alert")).toBeNull();
  });

  // AC: SPEC-0011 AC-07
  it("explains a cancel that lost the race against the commit (409 transfer_committing)", async () => {
    signIn();
    serveServer(makeTransfer({ state: "verified", phase: "verified" }));
    network.use(
      onPost("/api/application/servers/{server_id}/transfer/cancel", () =>
        problem("transfer_committing"),
      ),
    );
    const { user } = renderApp(PATH);
    const section = await screen.findByRole("region", { name: "Transfer" });
    await user.click(await within(section).findByRole("button", { name: "Cancel transfer" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Cancel transfer" }));
    await waitFor(() =>
      expect(within(dialog).getByRole("alert")).toHaveTextContent(
        "The transfer is already being committed on the target node and can no longer be canceled.",
      ),
    );
  });

  it("reverts a commit_failed transfer to the source node (AC-2)", async () => {
    signIn();
    serveServer(
      makeTransfer({ state: "commit_failed", phase: "publishing", error_code: "node_offline" }),
    );
    let reverts = 0;
    network.use(
      onPost("/api/application/servers/{server_id}/transfer/revert", () => {
        reverts += 1;
        return json(makeTransfer({ state: "reverting" }), 202);
      }),
    );
    const { user } = renderApp(PATH);
    const section = await screen.findByRole("region", { name: "Transfer" });
    expect(await within(section).findByText(/The node is offline\./)).toBeVisible();
    const cancel = within(section).getByRole("button", { name: "Cancel transfer" });
    expect(cancel).toBeDisabled();
    expect(cancel).toHaveAccessibleDescription(
      /revert it to run the server on the source node again/,
    );
    await user.click(within(section).getByRole("button", { name: "Revert to the source node" }));
    const dialog = await screen.findByRole("alertdialog", {
      name: "Revert Lobby to the source node?",
    });
    await user.click(within(dialog).getByRole("button", { name: "Revert" }));
    await waitFor(() => expect(reverts).toBe(1));
    expect(await within(section).findByText("The transfer is being reverted.")).toBeVisible();
  });

  // AC: SPEC-0011 AC-07
  it("shows the last transfer and offers a new one once it ended", async () => {
    signIn();
    serveServer(
      makeTransfer({
        state: "done",
        phase: "published",
        finished_at: "2026-11-25T08:10:00Z",
        bytes_done: 4 * 1024 ** 3,
      }),
    );
    renderApp(PATH);
    const section = await screen.findByRole("region", { name: "Transfer" });
    expect(await within(section).findByText("Last transfer")).toBeVisible();
    expect(document.querySelector('[data-transfer-state="done"]')).toHaveTextContent("Done");
    expect(
      await within(section).findByRole("button", { name: "Move to another node" }),
    ).toBeEnabled();
    expect(within(section).queryByRole("button", { name: "Cancel transfer" })).toBeNull();
  });
});

describe("/admin/transfers and batches", () => {
  // AC: SPEC-0011 AC-07
  it("lists the running transfers and shows an empty state", async () => {
    signIn();
    serveNodes();
    network.use(
      onGet("/api/application/servers", () => json({ data: [], next_cursor: null })),
      onGet("/api/application/transfers", ({ request }) => {
        const state = new URL(request.url).searchParams.get("state");
        return json({
          data: state === "active" ? [makeTransfer({ batch_id: BATCH_ID })] : [],
          next_cursor: null,
        });
      }),
    );
    const { user } = renderApp("/admin/transfers");
    // Task: TASK-0311 AC-05
    // A table: one row per transfer with the server as its row header.
    const list = await screen.findByRole("table", { name: "Transfers" });
    expect(within(list).getAllByRole("row")).toHaveLength(2);
    expect(within(list).getByRole("rowheader")).toHaveTextContent(SERVER_ID);
    expect(list).toHaveTextContent("From node-1 to Rechenzentrum-Helsinki");
    expect(within(list).getByRole("link", { name: "Open the batch" })).toHaveAttribute(
      "href",
      `/admin/transfers/batches/${BATCH_ID}`,
    );
    await user.selectOptions(screen.getByRole("combobox", { name: "Show" }), "failed");
    expect(await screen.findByText("No transfer matches this filter.")).toBeVisible();
    // Every transfer is not a filter: there simply was none.
    await user.selectOptions(screen.getByRole("combobox", { name: "Show" }), "all");
    expect(await screen.findByText("No transfers yet")).toBeVisible();
  });

  // AC: SPEC-0011 AC-07
  it("cancels a batch; transfers already committing continue (D35(8))", async () => {
    signIn();
    serveNodes();
    let canceled = false;
    const batch = (): Schemas["TransferBatch"] => ({
      id: BATCH_ID,
      target_node_id: NODE_3,
      requested_by: null,
      created_at: "2026-11-25T09:00:00Z",
      summary: {
        total: 3,
        pending: 0,
        active: canceled ? 1 : 2,
        done: 0,
        failed: 0,
        canceled: canceled ? 1 : 0,
        reverted: 0,
      },
      transfers: [
        {
          server_id: SERVER_ID,
          transfer_id: "trf_01jd0000000000000000000001",
          state: canceled ? "canceled" : "streaming",
          error_code: null,
        },
        {
          server_id: "srv_01jd0000000000000000000003",
          transfer_id: "trf_01jd0000000000000000000002",
          state: "committing",
          error_code: "transfer_verification_failed",
        },
      ],
    });
    network.use(
      onGet("/api/application/servers", () => json({ data: [], next_cursor: null })),
      onGet("/api/application/transfers/batches/{batch_id}", () => json(batch())),
      onPost("/api/application/transfers/batches/{batch_id}/cancel", () => {
        canceled = true;
        return json(batch(), 202);
      }),
    );
    const { user } = renderApp(`/admin/transfers/batches/${BATCH_ID}`);
    const summary = await screen.findByRole("region", { name: "Summary" });
    expect(summary).toHaveTextContent("To Rechenzentrum-Helsinki");
    expect(summary.querySelector("[data-summary=batch]")).toHaveTextContent(
      "Servers3Waiting0Running2",
    );
    expect(screen.getByRole("region", { name: "Transfers of the batch" })).toHaveTextContent(
      "1 more transfers are on nodes you cannot see; the summary counts them.",
    );
    await user.click(screen.getByRole("button", { name: "Cancel the batch" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Cancel the batch?" });
    expect(dialog).toHaveTextContent("Transfers that are already being committed finish.");
    expect(within(dialog).getByRole("button", { name: "Keep running" })).toBeVisible();
    expect(within(dialog).queryByRole("button", { name: "Cancel" })).toBeNull();
    await user.click(within(dialog).getByRole("button", { name: "Cancel the batch" }));
    expect(await screen.findByText("The batch is being canceled.")).toBeVisible();
    // Only the committing transfer is left: nothing can be canceled any more.
    const button = screen.getByRole("button", { name: "Cancel the batch" });
    expect(button).toBeDisabled();
    expect(button).toHaveAccessibleDescription(/nothing can be canceled any more/);
  });
});
