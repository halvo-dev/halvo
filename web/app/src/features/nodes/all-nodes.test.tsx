// Audit WEB-08 (TASK-0230): every node picker reads the node list through one
// loader that drains every page (≤ 256 nodes) under one permission rule
// (admin.nodes.read, which listNodes needs), so a node beyond the first page
// can be chosen everywhere.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Schemas } from "@/lib/api";
import { makeAdminBackup } from "@/mocks/backup-fixtures";
import { makeNode, makeUser } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const LAST = "node_01jd0000000000000000000150";

/** 150 nodes in pages of the requested size (the panel caps a page at 100). */
function serveManyNodes() {
  const nodes = Array.from({ length: 150 }, (_, index) =>
    makeNode({
      id: `node_01jd0000000000000000000${String(index + 1).padStart(3, "0")}`,
      name: `node-${index + 1}`,
    }),
  );
  const requests: string[] = [];
  network.use(
    onGet("/api/application/nodes", ({ request }) => {
      const url = new URL(request.url);
      requests.push(url.search);
      const limit = Math.min(Number(url.searchParams.get("limit") ?? "25"), 100);
      const start = Number(url.searchParams.get("cursor") ?? "0");
      const end = start + limit;
      return json({
        data: nodes.slice(start, end),
        next_cursor: end < nodes.length ? String(end) : null,
      });
    }),
    onGet("/api/application/nodes/{node_id}", ({ params }) =>
      json(makeNode({ id: params.node_id })),
    ),
    onGet("/api/application/nodes/{node_id}/allocations", () =>
      json({ data: [], next_cursor: null }),
    ),
    onGet("/api/application/servers", () => json({ data: [], next_cursor: null })),
    onGet("/api/application/eggs", () => json({ data: [], next_cursor: null })),
  );
  return requests;
}

describe("one all-nodes loader (audit WEB-08)", () => {
  it("offers a node beyond the first page when creating a server", async () => {
    signIn();
    serveManyNodes();
    renderApp("/admin/servers/new");
    const select = await screen.findByLabelText("Node");
    expect(await within(select).findByRole("option", { name: "node-150" })).toHaveValue(LAST);
  });

  it("filters backups by a node beyond the first page", async () => {
    signIn();
    serveManyNodes();
    network.use(
      onGet("/api/application/backups", () =>
        json({ data: [makeAdminBackup()], next_cursor: null }),
      ),
    );
    renderApp("/admin/backups");
    const select = await screen.findByLabelText("Node");
    expect(await within(select).findByRole("option", { name: "node-150" })).toHaveValue(LAST);
  });

  it("asks for admin.nodes.read instead of requesting the list without it", async () => {
    const grants: Schemas["AdminGrant"][] = [
      { permission: "admin.servers.create", scope: { all: true, node_ids: [] } },
    ];
    signIn(makeUser({ root_admin: false }), grants);
    const requests = serveManyNodes();
    renderApp("/admin/servers/new");
    expect(
      await screen.findByText("Choosing nodes needs the permission to see nodes."),
    ).toBeInTheDocument();
    await waitFor(() => expect(screen.getByLabelText("Node")).toBeDisabled());
    expect(requests).toEqual([]);
  });
});
