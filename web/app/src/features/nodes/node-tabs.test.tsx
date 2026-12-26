// TASK-0640 Q2: the node page and its ports page share one header and one row
// of tabs (route.tsx), but not their permission: each address asks only for
// what it needs itself. The panel knows one permission for both today, so the
// cases "only one of them" set the answer of `useNodeAccess`.
import { act, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { NodeAccess } from "@/features/nodes/node-access";
import { makeAllocation, makeResourceNode, makeUser } from "@/mocks/fixtures";
import { json, onGet, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const access = vi.hoisted((): { override: NodeAccess | undefined } => ({ override: undefined }));
vi.mock(import("@/features/nodes/node-access"), async (original) => {
  const actual = await original();
  return {
    ...actual,
    useNodeAccess: (nodeId: string) => {
      const real = actual.useNodeAccess(nodeId);
      return access.override ?? real;
    },
  };
});

const NODE_ID = "node_01jd0000000000000000000001";
const PAGE = `/admin/nodes/${NODE_ID}`;
const PORTS = `${PAGE}/allocations`;
const DENIED = "You do not have permission to manage nodes.";

/** Serves the node with a warning and one port, and counts who asked for what. */
function serve() {
  const calls = { node: 0, ports: 0, stats: 0 };
  serveAdminServers([]);
  server.use(
    onGet("/api/application/nodes/{node_id}", () => {
      calls.node += 1;
      return json(makeResourceNode({ status: "offline", disk_quota_mode: "measured" }));
    }),
    onGet("/api/application/nodes/{node_id}/allocations", () => {
      calls.ports += 1;
      return json({ data: [makeAllocation()], next_cursor: null });
    }),
    onGet("/api/application/nodes/{node_id}/stats", () => {
      calls.stats += 1;
      return problem("not_implemented");
    }),
  );
  return calls;
}

const tabNames = () => screen.getAllByRole("tab").map((tab) => tab.textContent);

beforeEach(() => {
  access.override = undefined;
});

describe("who may open which tab", () => {
  it("shows all tabs and the node's state to someone with both", async () => {
    signIn();
    serve();
    renderApp(PORTS);
    expect(await screen.findByRole("table", { name: "Ports of node-1" })).toBeInTheDocument();
    expect(tabNames()).toEqual(["Overview", "Ports", "Servers", "Settings"]);
    expect(screen.getByText("The node is offline")).toBeInTheDocument();
    expect(screen.getByText("https://node-1.example.com:8443")).toBeInTheDocument();
  });

  it("shows only the ports to someone who may only see the ports", async () => {
    access.override = { node: false, ports: true, servers: false };
    signIn();
    const calls = serve();
    renderApp(PORTS);
    expect(await screen.findByRole("table", { name: "Ports of node-1" })).toBeInTheDocument();
    expect(tabNames()).toEqual(["Ports"]);
    // No status, address, warning or usage of the node.
    expect(screen.queryByText("The node is offline")).not.toBeInTheDocument();
    expect(document.querySelector("[data-node-notices]")).toBeNull();
    expect(screen.queryByText("https://node-1.example.com:8443")).not.toBeInTheDocument();
    expect(calls.stats).toBe(0);
  });

  it("refuses the node page to someone who may only see the ports, without a request", async () => {
    access.override = { node: false, ports: true, servers: false };
    signIn();
    const calls = serve();
    renderApp(PAGE);
    expect(await screen.findByText(DENIED)).toBeInTheDocument();
    expect(screen.queryByRole("tab")).not.toBeInTheDocument();
    expect(calls).toEqual({ node: 0, ports: 0, stats: 0 });
  });

  it("hides and refuses the ports to someone who may only see the node", async () => {
    access.override = { node: true, ports: false, servers: true };
    signIn();
    const calls = serve();
    const { router } = renderApp(PAGE);
    await screen.findByRole("heading", { level: 1, name: "node-1" });
    await waitFor(() => expect(tabNames()).toEqual(["Overview", "Servers", "Settings"]));
    expect(calls.ports).toBe(0);
    await act(() => router.navigate({ href: PORTS }));
    expect(await screen.findByText(DENIED)).toBeInTheDocument();
    expect(calls.ports).toBe(0);
  });

  it("asks the real permission for both addresses", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false }));
    const calls = serve();
    renderApp(PORTS);
    expect(await screen.findByText(DENIED)).toBeInTheDocument();
    expect(calls).toEqual({ node: 0, ports: 0, stats: 0 });
  });
});

describe("two addresses, one page", () => {
  it("sends the old ?tab=ports link on with its other parameters, and Back does not loop", async () => {
    signIn();
    serve();
    server.use(onGet("/api/application/nodes", () => json({ data: [], next_cursor: null })));
    const { router } = renderApp("/admin/nodes");
    await screen.findByRole("heading", { level: 1, name: "Nodes" });
    await act(() => router.navigate({ href: `${PAGE}?tab=ports&assigned=false&mock=servers` }));
    await screen.findByRole("table", { name: "Ports of node-1" });
    expect(router.state.location.pathname).toBe(PORTS);
    expect(router.state.location.search).toMatchObject({ assigned: false, mock: "servers" });
    expect(router.state.location.search).not.toHaveProperty("tab");

    act(() => router.history.back());
    expect(await screen.findByRole("heading", { level: 1, name: "Nodes" })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe("/admin/nodes");
  });

  it("keeps the focus on the tab when the address changes", async () => {
    signIn();
    serve();
    const { user, router } = renderApp(PAGE);
    await user.click(await screen.findByRole("tab", { name: "Ports" }));
    await waitFor(() => expect(router.state.location.pathname).toBe(PORTS));
    await waitFor(() => expect(screen.getByRole("tab", { name: "Ports" })).toHaveFocus());
    await user.click(screen.getByRole("tab", { name: "Overview" }));
    await waitFor(() => expect(router.state.location.pathname).toBe(PAGE));
    await waitFor(() => expect(screen.getByRole("tab", { name: "Overview" })).toHaveFocus());
  });

  it("keeps unsaved settings while the ports are open", async () => {
    signIn();
    serve();
    const { user, router } = renderApp(`${PAGE}?tab=settings`);
    const reserve = await screen.findByLabelText("Memory reserve for the host (MiB)");
    await user.clear(reserve);
    await user.type(reserve, "2048");
    await user.click(screen.getByRole("tab", { name: "Ports" }));
    await waitFor(() => expect(router.state.location.pathname).toBe(PORTS));
    await user.click(screen.getByRole("tab", { name: "Settings" }));
    await waitFor(() => expect(router.state.location.pathname).toBe(PAGE));
    expect(screen.getByLabelText("Memory reserve for the host (MiB)")).toHaveValue(2048);
  });

  it.each([
    ["the node page", PAGE],
    ["the ports", PORTS],
  ])("says once that the node is missing on %s", async (_name, path) => {
    signIn();
    serve();
    server.use(onGet("/api/application/nodes/{node_id}", () => problem("not_found")));
    renderApp(path);
    expect(await screen.findAllByText("This node does not exist.")).toHaveLength(1);
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    expect(screen.getAllByRole("heading", { level: 1 })).toHaveLength(1);
    expect(screen.queryByRole("tab")).not.toBeInTheDocument();
  });

  it("offers one retry when the node cannot be loaded", async () => {
    signIn();
    serve();
    server.use(onGet("/api/application/nodes/{node_id}", () => problem("internal")));
    renderApp(PORTS);
    const alert = await screen.findByRole("alert");
    expect(within(alert).getAllByRole("button")).toHaveLength(1);
    expect(screen.getAllByRole("alert")).toHaveLength(1);
  });
});
