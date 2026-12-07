// TASK-0222 AC-05 (SPEC-0006 D115, audit J-09): the move of an orphaned
// gateway repository off a lost node, offered on the global backup list to
// root admins only and only when the backup's node is lost, sent in sudo
// mode with the chosen destination, with a clear refusal text.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Schemas } from "@/lib/api";
import { makeAdminBackup } from "@/mocks/backup-fixtures";
import { makeNode, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { serveSudo } from "@/test/auth";
import { server as network } from "@/test/msw";

const LOST = "node_01jd0000000000000000000001";
const DEST = "node_01jd0000000000000000000002";
const GONE = "node_01jd0000000000000000000003";
const REPO = "brp_01jd0000000000000000000001";

function serve(backups: Schemas["AdminBackup"][], lost: Partial<Schemas["Node"]>) {
  network.use(
    onGet("/api/application/backups", () => json({ data: backups, next_cursor: null })),
    onGet("/api/application/nodes", () =>
      json({
        data: [
          makeNode({ id: LOST, name: "lost", status: "offline", ...lost }),
          makeNode({ id: DEST, name: "spare", last_seen_at: new Date().toISOString() }),
          makeNode({
            id: GONE,
            name: "gone",
            status: "offline",
            decommissioned_at: "2026-11-27T10:00:00Z",
          }),
        ],
        next_cursor: null,
      }),
    ),
  );
}

const orphan = makeAdminBackup({
  orphaned: true,
  server_id: null,
  node_id: LOST,
  repository_id: REPO,
});

describe("move a backup repository (TASK-0222)", () => {
  // TASK-0222 AC-05
  it("moves the repository of a lost node to the chosen node", async () => {
    signIn();
    serveSudo();
    serve([orphan], { decommissioned_at: "2026-11-28T10:00:00Z" });
    const bodies: Schemas["BackupRepositoryMoveRequest"][] = [];
    network.use(
      onPost("/api/application/backup-repositories/{repository_id}/move", async ({ request }) => {
        bodies.push(await request.json());
        return json({
          repository_id: REPO,
          target_id: "bkt_01jd0000000000000000000001",
          node_id: DEST,
          previous_node_id: LOST,
        });
      }),
    );
    const { user } = renderApp("/admin/backups");
    const card = (await screen.findByRole("rowheader", { name: new RegExp(orphan.name) }))
      .parentElement as HTMLElement;
    expect(await within(card).findByText(/The node of this backup is lost/)).toBeInTheDocument();
    await user.click(
      within(card).getByRole("button", { name: `Move to another node: ${orphan.name}` }),
    );
    const dialog = await screen.findByRole("dialog", { name: "Move the backup repository" });
    expect(dialog).toHaveTextContent("the lost node's password stops working");
    const select = await within(dialog).findByLabelText("Destination node");
    const options = within(select)
      .getAllByRole("option")
      .map((option) => option.textContent);
    expect(options).toEqual(["spare"]);
    await user.click(within(dialog).getByRole("button", { name: "Move repository" }));
    await waitFor(() => expect(bodies).toEqual([{ node_id: DEST }]));
    expect(await screen.findByText(/The repository was moved to spare\./)).toBeInTheDocument();
  });

  // TASK-0222 AC-05
  it("explains a refusal and keeps the dialog open", async () => {
    signIn();
    serveSudo();
    serve([orphan], { last_seen_at: null });
    network.use(
      onPost("/api/application/backup-repositories/{repository_id}/move", () =>
        problem("conflict"),
      ),
    );
    const { user } = renderApp("/admin/backups");
    await user.click(
      await screen.findByRole("button", { name: `Move to another node: ${orphan.name}` }),
    );
    const dialog = await screen.findByRole("dialog", { name: "Move the backup repository" });
    await within(dialog).findByLabelText("Destination node");
    await user.click(within(dialog).getByRole("button", { name: "Move repository" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "unseen for at least 24 hours",
    );
  });

  // TASK-0222 AC-05
  it("is not offered for a node seen recently, a node-local repository or a server's repository", async () => {
    signIn();
    const local = makeAdminBackup({
      id: "bkp_01jd0000000000000000000002",
      name: "Local",
      orphaned: true,
      server_id: null,
      node_id: GONE,
      target_kind: "node_local",
    });
    const owned = makeAdminBackup({
      id: "bkp_01jd0000000000000000000003",
      name: "Owned",
      node_id: GONE,
    });
    // A movable orphan of the decommissioned node proves the nodes were loaded.
    const control = makeAdminBackup({
      id: "bkp_01jd0000000000000000000004",
      name: "Control",
      orphaned: true,
      server_id: null,
      node_id: GONE,
      repository_id: "brp_01jd0000000000000000000004",
    });
    serve([orphan, local, owned, control], { last_seen_at: new Date().toISOString() });
    renderApp("/admin/backups");
    await screen.findByRole("button", { name: "Move to another node: Control" });
    expect(screen.getAllByRole("button", { name: /Move to another node/ })).toHaveLength(1);
  });

  // TASK-0222 AC-05
  it("is for root admins only", async () => {
    signIn(makeUser({ root_admin: false }), [
      { permission: "admin.backups.read", scope: { all: true, node_ids: [] } },
      { permission: "admin.backups.manage", scope: { all: true, node_ids: [] } },
    ]);
    serve([orphan], { decommissioned_at: "2026-11-28T10:00:00Z" });
    renderApp("/admin/backups");
    await screen.findByRole("rowheader", { name: new RegExp(orphan.name) });
    expect(screen.queryByRole("button", { name: /Move to another node/ })).toBeNull();
  });
});
