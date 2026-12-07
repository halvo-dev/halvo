// TASK-0218 AC-06 (SPEC-0006 D114): the decommission section of the node page
// is for root admins only, disabled while the node is online, asks for the
// typed node name in an irreversible confirmation that names what is lost
// and points to "Create a server from it" for gateway backups, sends the
// request body and reports the result; a decommissioned node can be deleted.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Schemas } from "@/lib/api";
import { makeAdminBackup } from "@/mocks/backup-fixtures";
import { makeResourceNode, makeResourceServer, makeUser } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { serveSudo } from "@/test/auth";
import { server as network } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const NODE_ID = "node_01jd0000000000000000000001";

function serveNode(over: Partial<Schemas["Node"]>) {
  const node = makeResourceNode(over);
  serveAdminServers([makeResourceServer()]);
  network.use(onGet("/api/application/nodes/{node_id}", () => json(node)));
  return node;
}

describe("node decommission (TASK-0218)", () => {
  it("is hidden from admins who are not root", async () => {
    signIn(makeUser({ root_admin: false }), [
      { permission: "admin.nodes.read", scope: { all: true, node_ids: [] } },
      { permission: "admin.nodes.manage", scope: { all: true, node_ids: [] } },
    ]);
    const node = serveNode({ status: "offline" });
    renderApp(`/admin/nodes/${NODE_ID}?tab=settings`);
    await screen.findByRole("heading", { level: 1, name: node.name });
    expect(document.querySelector("[data-decommissioned]")).toBeNull();
    expect(screen.queryByRole("button", { name: /Decommission node/ })).toBeNull();
  });

  it("is disabled while the node is online", async () => {
    signIn();
    serveNode({ status: "online" });
    renderApp(`/admin/nodes/${NODE_ID}?tab=settings`);
    const button = await screen.findByRole("button", { name: "Decommission node…" });
    expect(button).toBeDisabled();
    expect(document.querySelector("[data-decommission-online]")).toHaveTextContent(
      "Stop its daemon first",
    );
  });

  it("confirms with the typed name and reports the result", async () => {
    signIn();
    serveSudo();
    const node = serveNode({ status: "offline" });
    const bodies: Schemas["NodeDecommissionRequest"][] = [];
    network.use(
      onPost("/api/application/nodes/{node_id}/decommission", async ({ request }) => {
        bodies.push(await request.json());
        return json({
          node_id: NODE_ID,
          servers_purged: 3,
          servers_waiting: 1,
          servers_kept: 0,
          transfers_finished: 2,
          node_local_repositories_lost: 1,
        });
      }),
    );
    const { user } = renderApp(`/admin/nodes/${NODE_ID}?tab=settings`);
    await user.click(await screen.findByRole("button", { name: "Decommission node…" }));
    const dialog = await screen.findByRole("alertdialog", { name: `Decommission ${node.name}?` });
    expect(dialog).toHaveTextContent("This cannot be undone.");
    expect(dialog).toHaveTextContent("deletes every server of the node in the panel for good");
    expect(dialog).toHaveTextContent("loses every backup that is stored on the node itself.");
    expect(dialog).toHaveTextContent("Create a server from it");
    const confirm = within(dialog).getByRole("button", { name: "Decommission node" });
    expect(confirm).toBeDisabled();
    const input = within(dialog).getByLabelText(`Type the node name “${node.name}” to confirm`);
    await user.type(input, "wrong");
    expect(confirm).toBeDisabled();
    await user.clear(input);
    await user.type(input, node.name);
    await user.click(within(dialog).getByRole("checkbox", { name: "Keep the gateway backups" }));
    await user.click(confirm);
    await waitFor(() => expect(bodies).toEqual([{ confirm_name: node.name, keep_backups: false }]));
    const status = document.querySelector("[data-decommission-status]");
    await waitFor(() => expect(status).toHaveTextContent("The node was decommissioned."));
    expect(status).toHaveTextContent("3 servers were deleted.");
    expect(status).toHaveTextContent("1 server is deleted once another node");
    expect(status).toHaveTextContent("1 backup repository on the node itself is lost.");
  });

  it("explains a refusal and keeps the dialog open", async () => {
    signIn();
    serveSudo();
    const node = serveNode({ status: "offline" });
    network.use(onPost("/api/application/nodes/{node_id}/decommission", () => problem("conflict")));
    const { user } = renderApp(`/admin/nodes/${NODE_ID}?tab=settings`);
    await user.click(await screen.findByRole("button", { name: "Decommission node…" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.type(
      within(dialog).getByLabelText(`Type the node name “${node.name}” to confirm`),
      node.name,
    );
    await user.click(within(dialog).getByRole("button", { name: "Decommission node" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("The node is online again");
  });

  // TASK-0222 AC-05
  it("offers to move the gateway backups of a decommissioned node", async () => {
    signIn();
    serveSudo();
    serveNode({ status: "offline", decommissioned_at: "2026-11-28T10:00:00Z" });
    const repo = "brp_01jd0000000000000000000001";
    const orphan = { orphaned: true, server_id: null, node_id: NODE_ID, repository_id: repo };
    const queries: string[] = [];
    const bodies: unknown[] = [];
    network.use(
      onGet("/api/application/backups", ({ request }) => {
        queries.push(new URL(request.url).search);
        return json({
          data: [
            makeAdminBackup(orphan),
            makeAdminBackup({ ...orphan, id: "bkp_01jd0000000000000000000002" }),
            makeAdminBackup({
              ...orphan,
              id: "bkp_01jd0000000000000000000003",
              repository_id: "brp_01jd0000000000000000000003",
              target_kind: "node_local",
            }),
          ],
          next_cursor: null,
        });
      }),
      onGet("/api/application/nodes", () =>
        json({
          data: [
            makeResourceNode({ id: NODE_ID, decommissioned_at: "2026-11-28T10:00:00Z" }),
            makeResourceNode({ id: "node_01jd0000000000000000000002", name: "spare" }),
          ],
          next_cursor: null,
        }),
      ),
      onPost("/api/application/backup-repositories/{repository_id}/move", async ({ request }) => {
        bodies.push(await request.json());
        return json({
          repository_id: repo,
          target_id: "bkt_01jd0000000000000000000001",
          node_id: "node_01jd0000000000000000000002",
          previous_node_id: NODE_ID,
        });
      }),
    );
    const { user } = renderApp(`/admin/nodes/${NODE_ID}?tab=settings`);
    const section = await screen.findByRole("region", { name: "Gateway backups of this node" });
    const items = await within(section).findAllByRole("listitem");
    expect(items).toHaveLength(1);
    expect(items[0]).toHaveTextContent("Deleted server “Lobby”: 2 backups");
    expect(queries[0]).toContain(`node_id=${NODE_ID}`);
    expect(queries[0]).toContain("orphaned=true");
    await user.click(within(section).getByRole("button", { name: "Move to another node: Lobby" }));
    const dialog = await screen.findByRole("dialog", { name: "Move the backup repository" });
    await within(dialog).findByLabelText("Destination node");
    await user.click(within(dialog).getByRole("button", { name: "Move repository" }));
    await waitFor(() => expect(bodies).toEqual([{ node_id: "node_01jd0000000000000000000002" }]));
    expect(
      await within(section).findByText(/The repository was moved to spare\./),
    ).toBeInTheDocument();
  });

  it("deletes a decommissioned node", async () => {
    signIn();
    serveSudo();
    const node = serveNode({ status: "offline", decommissioned_at: "2026-11-28T10:00:00Z" });
    let deleted = 0;
    network.use(
      onDelete("/api/application/nodes/{node_id}", () => {
        deleted++;
        return new Response(null, { status: 204 });
      }),
      onGet("/api/application/nodes", () => json({ data: [], next_cursor: null })),
    );
    const { user } = renderApp(`/admin/nodes/${NODE_ID}?tab=settings`);
    expect(await screen.findByText(/This node was decommissioned on/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Delete node…" }));
    const dialog = await screen.findByRole("alertdialog", { name: `Delete ${node.name}?` });
    await user.click(within(dialog).getByRole("button", { name: "Delete node" }));
    await waitFor(() => expect(deleted).toBe(1));
  });
});
