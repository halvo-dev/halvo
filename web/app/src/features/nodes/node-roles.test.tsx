// TASK-0640 Q2 (finding 5 of the admin forms review): the node pages for roles
// that are not root. A control the panel would refuse is not offered, no page
// sends a request the panel would refuse, and what a role may use today stays.
import { act, screen, waitFor, within } from "@testing-library/react";
import { HttpResponse, http } from "msw";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { AdminGrants } from "@/lib/admin-grants";
import type { Node } from "@/lib/api";
import { makeAllocation, makeResourceNode, makeResourceServer, makeUser } from "@/mocks/fixtures";
import { json, onGet, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

type Grant = AdminGrants["grants"][number];

const OWN = "node_01jd0000000000000000000001";
const OTHER = "node_01jd0000000000000000000002";
const DENIED = "You do not have permission to manage nodes.";
const READ_ONLY = "You can see the settings of this node, but not change them.";
const everywhere = { all: true, node_ids: [] };
const onlyOwn = { all: false, node_ids: [OWN] };
const read = (scope: Grant["scope"]): Grant => ({ permission: "admin.nodes.read", scope });
const manage = (scope: Grant["scope"]): Grant => ({ permission: "admin.nodes.manage", scope });

/** Requests outside the reads of `admin.nodes.read`: the panel refuses them for a reader. */
let refused: string[] = [];

/** The panel for a role: it answers the node reads and refuses all the rest. */
function serve(role: Grant[], node: Partial<Node> = {}) {
  signIn(makeUser({ root_admin: false }), role);
  const nodes = [
    makeResourceNode({ id: OWN, name: "node-1", ...node }),
    makeResourceNode({ id: OTHER, name: "node-2" }),
  ];
  const sees = (id: string) => role.some(({ scope }) => scope.all || scope.node_ids.includes(id));
  server.use(
    http.all("/api/application/*", ({ request }) => {
      refused.push(`${request.method} ${new URL(request.url).pathname}`);
      return HttpResponse.json({ code: "forbidden" }, { status: 403 });
    }),
  );
  // Later handlers win: what the role may read.
  server.use(
    onGet("/api/application/nodes", ({ request }) => {
      if (role.length === 0) {
        refused.push(`GET ${new URL(request.url).pathname}`);
        return problem("forbidden");
      }
      return json({ data: nodes.filter(({ id }) => sees(id)), next_cursor: null });
    }),
    onGet("/api/application/nodes/{node_id}", ({ params }) => {
      const found = nodes.find(({ id }) => id === params.node_id);
      if (found !== undefined && sees(found.id)) return json(found);
      refused.push(`GET ${params.node_id}`);
      return problem("forbidden");
    }),
    onGet("/api/application/nodes/{node_id}/allocations", ({ params }) => {
      if (sees(params.node_id)) {
        return json({
          data: [makeAllocation({ server_id: makeResourceServer().id })],
          next_cursor: null,
        });
      }
      refused.push(`GET ports of ${params.node_id}`);
      return problem("forbidden");
    }),
    onGet("/api/application/nodes/{node_id}/stats", () => problem("not_implemented")),
    // TASK-0596: admin.nodes.read reads these; the diagnostics need admin.nodes.manage.
    onGet("/api/application/nodes/{node_id}/docker/disk-usage", () => problem("not_implemented")),
    onGet("/api/application/nodes/{node_id}/docker/image-prune", () => problem("not_implemented")),
    onGet("/api/application/nodes/{node_id}/daemon-settings", () => problem("not_implemented")),
    onGet("/api/application/nodes/{node_id}/diagnostics", ({ params }) => {
      if (
        role.some(
          ({ permission, scope }) =>
            permission === "admin.nodes.manage" &&
            (scope.all || scope.node_ids.includes(params.node_id)),
        )
      ) {
        return problem("not_implemented");
      }
      refused.push(`GET diagnostics of ${params.node_id}`);
      return problem("forbidden");
    }),
  );
}

const tabNames = () => screen.getAllByRole("tab").map((tab) => tab.textContent);

beforeEach(() => {
  refused = [];
});

describe("a role with only admin.nodes.read", () => {
  it("lists the nodes without adding one and without tokens", async () => {
    serve([read(everywhere)], { status: "offline" });
    const { user } = renderApp("/admin/nodes");
    const card = await screen.findByRole("article", { name: "node-1" });
    expect(screen.getByRole("article", { name: "node-2" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Add a node" })).toBeNull();
    expect(within(card).queryByRole("button", { name: /enrollment token/ })).toBeNull();
    await user.click(within(card).getByRole("button", { name: "Actions for node-1" }));
    const items = (await screen.findAllByRole("menuitem")).map((item) => item.textContent);
    expect(items).toEqual(["Ports", "Settings"]);
    expect(refused).toEqual([]);
  });

  it("does not offer to add a node in an empty list", async () => {
    serve([read(everywhere)]);
    server.use(onGet("/api/application/nodes", () => json({ data: [], next_cursor: null })));
    renderApp("/admin/nodes");
    expect(await screen.findByText("No nodes yet")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Add a node" })).toBeNull();
  });

  it("reads the overview without a refused request", async () => {
    serve([read(everywhere)]);
    renderApp(`/admin/nodes/${OWN}`);
    await screen.findByRole("heading", { level: 1, name: "node-1" });
    // The servers of a node need a right of their own (admin.servers.read).
    expect(tabNames()).toEqual(["Overview", "Ports", "Settings"]);
    expect(await screen.findByRole("region", { name: "Usage" })).toBeInTheDocument();
    expect(refused).toEqual([]);
  });

  it("reads the settings, with nothing to save", async () => {
    serve([read(everywhere)]);
    renderApp(`/admin/nodes/${OWN}?tab=settings`);
    const panel = await screen.findByRole("tabpanel", { name: "Settings" });
    expect(await within(panel).findByText(READ_ONLY)).toBeInTheDocument();
    // The values stay readable and can be selected, but not changed.
    expect(within(panel).getByLabelText("Memory reserve for the host (MiB)")).toHaveAttribute(
      "readonly",
    );
    const editable = [...panel.querySelectorAll("input, textarea, select")].filter(
      (field) => !field.matches("[readonly], [disabled], [aria-disabled=true]"),
    );
    expect(editable).toEqual([]);
    expect(within(panel).queryAllByRole("button")).toEqual([]);
    expect(within(panel).queryByRole("region", { name: "Maintenance mode" })).toBeNull();
    expect(refused).toEqual([]);
  });

  it("reads the ports, with no action on them", async () => {
    serve([read(everywhere)]);
    renderApp(`/admin/nodes/${OWN}/allocations`);
    const table = await screen.findByRole("table", { name: "Ports of node-1" });
    expect(within(table).queryAllByRole("checkbox")).toEqual([]);
    expect(within(table).queryAllByRole("button")).toEqual([]);
    expect(screen.queryByRole("button", { name: "Create ports" })).toBeNull();
    expect(refused).toEqual([]);
  });
});

describe("a role limited to one node", () => {
  it("lists and opens its own node and closes the other one without asking for it", async () => {
    serve([read(onlyOwn)]);
    const { router } = renderApp("/admin/nodes");
    expect(await screen.findByRole("article", { name: "node-1" })).toBeInTheDocument();
    expect(screen.queryByRole("article", { name: "node-2" })).toBeNull();
    await act(() => router.navigate({ href: `/admin/nodes/${OWN}` }));
    await screen.findByRole("heading", { level: 1, name: "node-1" });
    for (const path of [`/admin/nodes/${OTHER}`, `/admin/nodes/${OTHER}/allocations`]) {
      await act(() => router.navigate({ href: path }));
      expect(await screen.findByText(DENIED)).toBeInTheDocument();
      expect(screen.queryByRole("tab")).toBeNull();
    }
    expect(refused).toEqual([]);
  });

  it("may change its node, but not enroll one: the panel wants that right on every node", async () => {
    serve([read(onlyOwn), manage(onlyOwn)], { status: "offline" });
    const { user, router } = renderApp("/admin/nodes");
    const card = await screen.findByRole("article", { name: "node-1" });
    expect(screen.queryByRole("button", { name: "Add a node" })).toBeNull();
    await user.click(within(card).getByRole("button", { name: "Actions for node-1" }));
    await screen.findAllByRole("menuitem");
    expect(screen.queryByRole("menuitem", { name: /enrollment token/ })).toBeNull();
    await user.keyboard("{Escape}");

    await act(() => router.navigate({ href: `/admin/nodes/${OWN}?tab=settings` }));
    const reserve = await screen.findByLabelText("Memory reserve for the host (MiB)");
    expect(reserve).not.toHaveAttribute("readonly");
    expect(screen.queryByText(READ_ONLY)).toBeNull();
    expect(screen.getByRole("region", { name: "Maintenance mode" })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Panel address" })).toBeNull();
    expect(refused).toEqual([]);
  });
});

describe("a role without any node permission", () => {
  it.each(["/admin/nodes", `/admin/nodes/${OWN}`, `/admin/nodes/${OWN}/allocations`])(
    "keeps %s closed without a request",
    async (path) => {
      serve([]);
      renderApp(path);
      expect(await screen.findByText(DENIED)).toBeInTheDocument();
      expect(screen.queryByRole("tab")).toBeNull();
      expect(screen.queryByRole("button", { name: "Add a node" })).toBeNull();
      expect(refused).toEqual([]);
    },
  );
});

describe("unsaved settings of a node", () => {
  it("ask once when the person leaves the node, and stay when refused", async () => {
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    serve([read(everywhere), manage(everywhere)]);
    const { user, router } = renderApp(`/admin/nodes/${OWN}?tab=settings`);
    const reserve = await screen.findByLabelText("Memory reserve for the host (MiB)");
    await user.clear(reserve);
    await user.type(reserve, "2048");
    // A second form with input of its own must not ask a second time.
    await user.type(screen.getByLabelText("Tags"), "x");
    await user.click(screen.getByRole("tab", { name: "Overview" }));
    await waitFor(() => expect(router.state.location.search).not.toHaveProperty("tab"));
    expect(confirm).not.toHaveBeenCalled();

    await user.click(screen.getByRole("link", { name: "All nodes" }));
    await waitFor(() => expect(confirm).toHaveBeenCalledTimes(1));
    expect(router.state.location.pathname).toBe(`/admin/nodes/${OWN}`);
    confirm.mockReturnValue(true);
    await user.click(screen.getByRole("link", { name: "All nodes" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/admin/nodes"));
    expect(confirm).toHaveBeenCalledTimes(2);
    confirm.mockRestore();
  });
});
