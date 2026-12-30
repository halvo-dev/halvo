// TASK-0109 review fixes (rv0109 F1–F7): node-scoped admin.servers.transfer
// (SPEC-0010 D4, D53; SPEC-0011 D2, D9, D12, D24, D35(8)), node lists behind
// admin.nodes.read with every page and their own loading, failure and
// permission states, focus after confirmed actions (WCAG 2.4.3), the
// "reverting" reason, named batch refusals and the auto `count` bound.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { AdminGrants } from "@/lib/admin-grants";
import type { Schemas } from "@/lib/api";
import { makeAdminServer, makeNode, makeServerAllocation, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { clientServerFor } from "@/mocks/merged-server-page";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

type Transfer = Schemas["Transfer"];
type Grant = AdminGrants["grants"][number];

const SERVER_ID = "srv_01jd0000000000000000000001";
// TASK-0435: the lifecycle section is on the merged server page's settings tab.
const PATH = `/servers/${SERVER_ID}/settings`;
const NODE_1 = "node_01jd0000000000000000000001";
const NODE_2 = "node_01jd0000000000000000000002";
const NODE_3 = "node_01jd0000000000000000000003";
const BATCH_ID = "tfb_01jd0000000000000000000001";
const holder = makeUser({ id: "usr_01jd0000000000000000000007", root_admin: false });

function grant(permission: string, nodeIds: string[] | null): Grant {
  return { permission, scope: { all: nodeIds === null, node_ids: nodeIds ?? [] } };
}

function nodeId(n: number): string {
  return `node_01jd${String(n).padStart(22, "0")}`;
}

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
    requested_by: null,
    created_at: "2026-11-25T08:00:00Z",
    started_at: "2026-11-25T08:00:05Z",
    finished_at: null,
    ...overrides,
  };
}

const threeNodes = () => [
  makeNode(),
  makeNode({ id: NODE_2, name: "node-2" }),
  makeNode({ id: NODE_3, name: "node-3" }),
];

type NodesResolver = Parameters<typeof onGet<"/api/application/nodes">>[1];

function servePage(
  transfer: Transfer | null,
  admin = makeAdminServer(),
  nodes: NodesResolver = () => json({ data: threeNodes(), next_cursor: null }),
) {
  network.use(
    onGet("/api/application/servers/{server_id}", () =>
      json({
        ...admin,
        server: {
          ...admin.server,
          transferring:
            transfer !== null &&
            !["done", "failed", "canceled", "reverted"].includes(transfer.state),
        },
      }),
    ),
    onGet("/api/application/servers/{server_id}/transfer", () =>
      transfer === null ? problem("not_found") : json(transfer),
    ),
    clientServerFor(admin),
    onGet("/api/application/nodes/{node_id}/allocations", () =>
      json({ data: [], next_cursor: null }),
    ),
    onGet("/api/application/eggs", () => json({ data: [], next_cursor: null })),
    onGet("/api/application/eggs/{egg_id}", () => problem("not_found")),
    onGet("/api/application/nodes", nodes),
  );
}

async function openDialog() {
  const { user } = renderApp(PATH);
  const section = await screen.findByRole("region", { name: "Transfer" });
  await user.click(await within(section).findByRole("button", { name: "Move to another node" }));
  const dialog = await screen.findByRole("dialog");
  return { user, dialog, section };
}

describe("F1: admin.servers.transfer is node-scoped", () => {
  it("offers only targets where the key is held, and no start on a server of another node", async () => {
    signIn(holder, [
      grant("admin.servers.read", null),
      grant("admin.nodes.read", null),
      grant("admin.servers.transfer", [NODE_1, NODE_2]),
    ]);
    servePage(null);
    const { dialog } = await openDialog();
    const target = within(dialog).getByRole("combobox", { name: "Target node" });
    await waitFor(() => expect(target).toBeEnabled());
    expect(within(target).getByRole("option", { name: "node-2" })).toBeEnabled();
    expect(
      within(target).getByRole("option", { name: "node-3 (no transfer permission)" }),
    ).toBeDisabled();
  });

  it("hides the start on a server whose node lacks the key", async () => {
    signIn(holder, [grant("admin.servers.read", null), grant("admin.servers.transfer", [NODE_2])]);
    servePage(null);
    renderApp(PATH);
    const section = await screen.findByRole("region", { name: "Transfer" });
    expect(
      await within(section).findByText("This server was never moved to another node."),
    ).toBeVisible();
    expect(within(section).queryByRole("button", { name: "Move to another node" })).toBeNull();
  });

  it("needs the key on the source and the target node to cancel", async () => {
    signIn(holder, [grant("admin.servers.read", null), grant("admin.servers.transfer", [NODE_1])]);
    servePage(makeTransfer());
    renderApp(PATH);
    const section = await screen.findByRole("region", { name: "Transfer" });
    expect(
      await within(section).findByText(
        /needs the transfer permission on both its source and its target node/,
      ),
    ).toBeVisible();
    expect(within(section).queryByRole("button", { name: "Cancel transfer" })).toBeNull();
  });

  it("offers in a batch only servers on nodes where the key is held", async () => {
    signIn(holder, [
      grant("admin.servers.read", null),
      grant("admin.nodes.read", null),
      grant("admin.servers.transfer", [NODE_1, NODE_3]),
    ]);
    network.use(
      onGet("/api/application/nodes", () => json({ data: threeNodes(), next_cursor: null })),
      onGet("/api/application/servers", () =>
        json({
          data: [
            {
              id: SERVER_ID,
              name: "Lobby",
              node_id: NODE_1,
              owner_id: holder.id,
              external_id: null,
              primary_allocation: null,
              runtime_state: "offline" as const,
              suspended: false,
              deletion_state: null,
            },
            {
              id: "srv_01jd0000000000000000000002",
              name: "Survival",
              node_id: NODE_2,
              owner_id: holder.id,
              external_id: null,
              primary_allocation: null,
              runtime_state: "offline" as const,
              suspended: false,
              deletion_state: null,
            },
          ],
          next_cursor: null,
        }),
      ),
    );
    renderApp("/admin/transfers/new");
    expect(await screen.findByRole("checkbox", { name: /^Lobby/ })).toBeEnabled();
    const survival = screen.getByRole("checkbox", { name: /^Survival/ });
    expect(survival).toBeDisabled();
    expect(survival.closest("label")).toHaveTextContent("no transfer permission there");
  });
});

describe("F2, F3: node lists", () => {
  it("needs admin.nodes.read for the target list, not admin.nodes.manage", async () => {
    signIn(holder, [grant("admin.servers.read", null), grant("admin.servers.transfer", null)]);
    let nodeReads = 0;
    servePage(null, makeAdminServer(), () => {
      nodeReads += 1;
      return json({ data: threeNodes(), next_cursor: null });
    });
    const { dialog } = await openDialog();
    const target = within(dialog).getByRole("combobox", { name: "Target node" });
    expect(target).toBeDisabled();
    expect(target).toHaveAccessibleDescription(
      "Choosing a target node needs the permission to see nodes.",
    );
    expect(nodeReads).toBe(0);
  });

  it("scopes the free allocations to admin.nodes.read on the target node", async () => {
    signIn(holder, [
      grant("admin.servers.read", null),
      grant("admin.servers.transfer", null),
      grant("admin.nodes.read", [NODE_1, NODE_2]),
    ]);
    servePage(null);
    const { user, dialog } = await openDialog();
    const target = within(dialog).getByRole("combobox", { name: "Target node" });
    await waitFor(() => expect(target).toBeEnabled());
    await user.selectOptions(target, NODE_3);
    expect(
      within(dialog).getByRole("radio", { name: "Choose free allocations of the target node" }),
    ).toBeDisabled();
    expect(dialog).toHaveTextContent(
      "Choosing allocations needs the permission to see the target node.",
    );
    await user.selectOptions(target, NODE_2);
    expect(
      within(dialog).getByRole("radio", { name: "Choose free allocations of the target node" }),
    ).toBeEnabled();
  });

  it("loads every page of nodes", async () => {
    signIn();
    const nodes = Array.from({ length: 30 }, (_, i) =>
      makeNode({ id: nodeId(i + 1), name: `node-${i + 1}` }),
    );
    servePage(null, makeAdminServer(), ({ request }) => {
      const cursor = new URL(request.url).searchParams.get("cursor");
      return cursor === null
        ? json({ data: nodes.slice(0, 25), next_cursor: "page-2" })
        : json({ data: nodes.slice(25), next_cursor: null });
    });
    const { dialog } = await openDialog();
    const target = within(dialog).getByRole("combobox", { name: "Target node" });
    expect(await within(target).findByRole("option", { name: "node-30" })).toBeEnabled();
    expect(target).toBeEnabled();
  });

  it("tells loading and failure apart from 'no other node'", async () => {
    signIn();
    servePage(null, makeAdminServer(), () => new Promise<never>(() => {}));
    const first = await openDialog();
    expect(within(first.dialog).getByRole("status")).toHaveTextContent("Loading the nodes…");
    expect(first.dialog).not.toHaveTextContent("There is no other node.");
    await first.user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("shows a failed node list with a retry", async () => {
    signIn();
    let calls = 0;
    servePage(null, makeAdminServer(), () => {
      calls += 1;
      return calls === 1 ? problem("internal") : json({ data: threeNodes(), next_cursor: null });
    });
    const { user, dialog } = await openDialog();
    expect(await within(dialog).findByText("The nodes could not be loaded.")).toBeVisible();
    expect(dialog).not.toHaveTextContent("There is no other node.");
    await user.click(within(dialog).getByRole("button", { name: "Try again" }));
    const target = within(dialog).getByRole("combobox", { name: "Target node" });
    await waitFor(() => expect(target).toBeEnabled());
  });
});

describe("F4: focus after a confirmed action", () => {
  it("moves focus to the section heading after cancel and after revert", async () => {
    signIn();
    servePage(makeTransfer());
    network.use(
      onPost("/api/application/servers/{server_id}/transfer/cancel", () =>
        json(makeTransfer({ state: "canceling" }), 202),
      ),
    );
    const { user } = renderApp(PATH);
    const section = await screen.findByRole("region", { name: "Transfer" });
    await user.click(await within(section).findByRole("button", { name: "Cancel transfer" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Cancel transfer" }));
    await waitFor(() =>
      expect(screen.getByRole("heading", { name: "Transfer", level: 2 })).toHaveFocus(),
    );
  });

  // Task: TASK-0577
  it("says nothing about a password when the data of a transfer is damaged", async () => {
    signIn();
    servePage(makeTransfer({ state: "commit_failed", error_code: "archive_invalid" }));
    renderApp(PATH);
    const section = await screen.findByRole("region", { name: "Transfer" });
    expect(
      await within(section).findByText(/^The archive is damaged or not supported\./),
    ).toBeVisible();
    expect(section).not.toHaveTextContent("password");
  });

  it("moves focus to the heading after a revert", async () => {
    signIn();
    servePage(makeTransfer({ state: "commit_failed", error_code: "node_offline" }));
    network.use(
      onPost("/api/application/servers/{server_id}/transfer/revert", () =>
        json(makeTransfer({ state: "reverting" }), 202),
      ),
    );
    const { user } = renderApp(PATH);
    const section = await screen.findByRole("region", { name: "Transfer" });
    await user.click(
      await within(section).findByRole("button", { name: "Revert to the source node" }),
    );
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Revert" }));
    await waitFor(() =>
      expect(screen.getByRole("heading", { name: "Transfer", level: 2 })).toHaveFocus(),
    );
  });

  it("moves focus to the h1 after a batch cancel", async () => {
    signIn();
    let canceled = false;
    const batch = (): Schemas["TransferBatch"] => ({
      id: BATCH_ID,
      target_node_id: NODE_3,
      requested_by: null,
      created_at: "2026-11-25T09:00:00Z",
      summary: {
        total: 1,
        pending: 0,
        active: canceled ? 0 : 1,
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
      ],
    });
    network.use(
      onGet("/api/application/nodes", () => json({ data: threeNodes(), next_cursor: null })),
      onGet("/api/application/servers", () => json({ data: [], next_cursor: null })),
      onGet("/api/application/transfers/batches/{batch_id}", () => json(batch())),
      onPost("/api/application/transfers/batches/{batch_id}/cancel", () => {
        canceled = true;
        return json(batch(), 202);
      }),
    );
    const { user } = renderApp(`/admin/transfers/batches/${BATCH_ID}`);
    await user.click(await screen.findByRole("button", { name: "Cancel the batch" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Cancel the batch" }));
    await waitFor(() =>
      expect(screen.getByRole("heading", { name: "Transfer batch", level: 1 })).toHaveFocus(),
    );
    // Nothing runs any more: the action is gone.
    expect(screen.queryByRole("button", { name: "Cancel the batch" })).toBeNull();
  });
});

describe("F5–F7", () => {
  it("explains a disabled cancel while reverting (F5)", async () => {
    signIn();
    servePage(makeTransfer({ state: "reverting" }));
    renderApp(PATH);
    const section = await screen.findByRole("region", { name: "Transfer" });
    const cancel = await within(section).findByRole("button", { name: "Cancel transfer" });
    expect(cancel).toBeDisabled();
    expect(cancel).toHaveAccessibleDescription(
      "The transfer is being reverted to the source node; it can no longer be canceled.",
    );
  });

  it("names the refused server of a batch with its problem (F6)", async () => {
    signIn();
    network.use(
      onGet("/api/application/nodes", () => json({ data: threeNodes(), next_cursor: null })),
      onGet("/api/application/servers", () =>
        json({
          data: [
            {
              id: SERVER_ID,
              name: "Lobby",
              node_id: NODE_1,
              owner_id: "usr_01jd0000000000000000000001",
              external_id: null,
              primary_allocation: null,
              runtime_state: "offline" as const,
              suspended: false,
              deletion_state: null,
            },
            {
              id: "srv_01jd0000000000000000000002",
              name: "Survival",
              node_id: NODE_1,
              owner_id: "usr_01jd0000000000000000000001",
              external_id: null,
              primary_allocation: null,
              runtime_state: "offline" as const,
              suspended: false,
              deletion_state: null,
            },
          ],
          next_cursor: null,
        }),
      ),
      onPost("/api/application/transfers/batch", () =>
        problem("transfer_exists", {
          errors: [{ pointer: "/server_ids/1", code: "transfer_exists" }],
        }),
      ),
    );
    const { user } = renderApp("/admin/transfers/new");
    await user.click(await screen.findByRole("checkbox", { name: /^Lobby/ }));
    await user.click(screen.getByRole("checkbox", { name: /^Survival/ }));
    const target = screen.getByRole("combobox", { name: "Target node" });
    await waitFor(() => expect(target).toBeEnabled());
    await user.selectOptions(target, NODE_3);
    await user.click(screen.getByRole("button", { name: "Start the transfers" }));
    expect(
      await screen.findByText(
        "Survival: One of the servers already has a transfer that has not finished.",
      ),
    ).toBeVisible();
  });

  // Task: TASK-0660 AC-01
  describe("a server with backups in several node-local targets", () => {
    const SURVIVAL = "srv_01jd0000000000000000000002";
    const refusal = (detail?: string) =>
      problem("validation_failed", {
        errors: [{ pointer: "/take_node_local_repository", code: "validation_failed" }],
        ...(detail !== undefined ? { detail } : {}),
      });

    async function moveBoth(answer: () => ReturnType<typeof problem>) {
      signIn();
      const listed = [
        { id: SERVER_ID, name: "Lobby" },
        { id: SURVIVAL, name: "Survival <b>EU</b>" },
      ].map((server) => ({
        ...server,
        node_id: NODE_1,
        owner_id: "usr_01jd0000000000000000000001",
        external_id: null,
        primary_allocation: null,
        runtime_state: "offline" as const,
        suspended: false,
        deletion_state: null,
      }));
      network.use(
        onGet("/api/application/nodes", () => json({ data: threeNodes(), next_cursor: null })),
        onGet("/api/application/servers", () => json({ data: listed, next_cursor: null })),
        onPost("/api/application/transfers/batch", answer),
      );
      const { user } = renderApp("/admin/transfers/new");
      await user.click(await screen.findByRole("checkbox", { name: /^Lobby/ }));
      await user.click(screen.getByRole("checkbox", { name: /^Survival/ }));
      const target = screen.getByRole("combobox", { name: "Target node" });
      await waitFor(() => expect(target).toBeEnabled());
      await user.selectOptions(target, NODE_3);
      const take = screen.getByRole("checkbox", { name: "Move the node-local backups along" });
      await user.click(take);
      await user.click(screen.getByRole("button", { name: "Start the transfers" }));
      return take;
    }

    it("names the server of a refused batch and the ways out, at the switch", async () => {
      const take = await moveBoth(() =>
        refusal(`Server ${SURVIVAL} has backups in more than one node-local backup target.`),
      );
      await waitFor(() => expect(take).toHaveFocus());
      expect(take).toHaveAccessibleDescription(
        /Nothing was started: Survival <b>EU<\/b> has backups in more than one node-local backup target.*delete the backups in all but one target\. Or do not move the node-local backups along: then all of them are deleted/,
      );
      expect(take).toBeInvalid();
      expect(screen.queryByRole("alert")).toBeNull();
    });

    it("says what is wrong also when the answer does not name the server", async () => {
      const take = await moveBoth(() => refusal());
      await waitFor(() => expect(take).toHaveFocus());
      expect(take).toHaveAccessibleDescription(/one of the servers has backups in more than one/);
    });

    it("says the same for a single transfer", async () => {
      signIn();
      servePage(null);
      network.use(onPost("/api/application/servers/{server_id}/transfer", () => refusal()));
      const { user, dialog } = await openDialog();
      const target = within(dialog).getByRole("combobox", { name: "Target node" });
      await user.selectOptions(
        target,
        await within(target).findByRole("option", { name: "node-3" }),
      );
      await user.click(within(dialog).getByRole("button", { name: "Start transfer" }));
      expect(await within(dialog).findByRole("alert")).toHaveTextContent(
        /Nothing was started: Lobby has backups in more than one node-local backup target/,
      );
    });
  });

  it("refuses the automatic choice for more than 20 allocations (F7)", async () => {
    signIn();
    const allocations = Array.from({ length: 21 }, (_, i) =>
      makeServerAllocation({
        id: `alloc_01jd${String(100 + i).padStart(22, "0")}`,
        port: 25565 + i,
        primary: i === 0,
      }),
    );
    servePage(null, makeAdminServer({ allocations }));
    const { dialog } = await openDialog();
    const auto = within(dialog).getByRole("radio", {
      name: "Choose automatically, as many as the server has",
    });
    expect(auto).toBeDisabled();
    expect(auto).toHaveAccessibleDescription(
      "The automatic choice picks at most 20 allocations, and this server has 21. Choose its allocations yourself.",
    );
    expect(
      within(dialog).getByRole("radio", { name: "Choose free allocations of the target node" }),
    ).toBeChecked();
  });
});
