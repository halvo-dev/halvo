// TASK-0321: filters of /admin/servers in the URL (node, egg, state, owner),
// the result line, "Reset filters", the empty filter result and the row menu
// with Edit (the admin page's details form in a side sheet).
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { validateAdminServerSearch } from "@/features/admin-servers/admin-server-search";
import type { AdminServerListItem } from "@/lib/api";
import {
  makeAdminServer,
  makeAdminServerListItem,
  makeEggSummary,
  makeNode,
  makeServer,
  PAPER_EGG_ID,
} from "@/mocks/fixtures";
import { json, onGet, onPatch } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const NODE_ID = "node_01jd0000000000000000000001";
const OTHER_NODE = "node_01jd0000000000000000000002";

function items(): AdminServerListItem[] {
  const states = ["running", "starting", "offline", "offline", "stopping"] as const;
  return states.map((runtime_state, index) =>
    makeAdminServerListItem({
      id: `srv_01jd000000000000000000000${index + 1}`,
      name: `Server ${index + 1}`,
      runtime_state,
      node_id: index === 4 ? OTHER_NODE : NODE_ID,
    }),
  );
}

/** Serves the list (filtering node and state like the panel) and records each request. */
function serveList(list: AdminServerListItem[] = items()) {
  const requests: URLSearchParams[] = [];
  network.use(
    onGet("/api/application/servers", ({ request }) => {
      const params = new URL(request.url).searchParams;
      requests.push(params);
      const node = params.get("node_id");
      const state = params.get("state");
      const data = list.filter(
        (item) =>
          (node === null || item.node_id === node) &&
          (state === null ||
            (state === "transitioning"
              ? item.runtime_state === "starting" || item.runtime_state === "stopping"
              : item.runtime_state === state)),
      );
      return json({ data, next_cursor: null });
    }),
    onGet("/api/application/nodes", () =>
      json({
        data: [makeNode(), makeNode({ id: OTHER_NODE, name: "node-2" })],
        next_cursor: null,
      }),
    ),
    onGet("/api/application/eggs", () => json({ data: [makeEggSummary()], next_cursor: null })),
    onGet("/api/application/activity", () => json({ data: [], next_cursor: null })),
  );
  return requests;
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("/admin/servers filters (TASK-0321)", () => {
  // Task: TASK-0321 AC-03
  // Task: TASK-0321 AC-04
  it("reads every filter from the URL and sends it to the panel", async () => {
    signIn();
    const requests = serveList();
    const { user } = renderApp(
      `/admin/servers?state=transitioning&node=${NODE_ID}&egg=${PAPER_EGG_ID}&q=Server`,
    );
    expect(await screen.findByRole("link", { name: "Server 2" })).toBeInTheDocument();
    const last = requests.at(-1);
    expect(last?.get("state")).toBe("transitioning");
    expect(last?.get("node_id")).toBe(NODE_ID);
    expect(last?.get("egg_id")).toBe(PAPER_EGG_ID);
    expect(last?.get("query")).toBe("Server");
    expect(screen.getByLabelText("State")).toHaveValue("transitioning");
    // Alpenglow: node, owner and egg are in the panel; its button counts them.
    const filters = screen.getByRole("button", { name: "Filters Active filters: 2" });
    expect(filters).toHaveAttribute("aria-expanded", "false");
    await user.click(filters);
    expect(filters).toHaveAttribute("aria-expanded", "true");
    expect(await screen.findByLabelText("Node")).toHaveValue(NODE_ID);
    expect(await screen.findByLabelText("Egg")).toHaveValue(PAPER_EGG_ID);
  });

  // Task: TASK-0321 AC-02
  // Task: TASK-0321 AC-04
  it("applies a select at once, counts the result and resets every filter", async () => {
    signIn();
    serveList();
    const { user, router, container } = renderApp("/admin/servers");
    await screen.findByRole("table");
    const search = container.querySelector("search");
    expect(search).toHaveAttribute("aria-label", "Filter servers");
    const toolbar = within(search as HTMLElement);
    await user.selectOptions(toolbar.getByLabelText("State"), "Starting or stopping");
    await waitFor(() => expect(router.state.location.search).toEqual({ state: "transitioning" }));
    expect(await screen.findByText("2 servers match the filters.")).toBeInTheDocument();
    await user.click(toolbar.getByRole("button", { name: "Filters" }));
    await user.selectOptions(await toolbar.findByLabelText("Node"), "node-2");
    await waitFor(() =>
      expect(router.state.location.search).toEqual({ state: "transitioning", node: OTHER_NODE }),
    );
    expect(await screen.findByText("1 server matches the filters.")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Reset filters" }));
    await waitFor(() => expect(router.state.location.search).toEqual({}));
    expect(toolbar.getByLabelText("Search servers")).toHaveFocus();
    expect(await screen.findByText("5 servers shown.")).toBeInTheDocument();
  });

  it("resets the filters of the panel only and returns the focus to its button", async () => {
    signIn();
    serveList();
    const { user, router } = renderApp(`/admin/servers?state=transitioning&node=${OTHER_NODE}`);
    await screen.findByRole("table");
    const filters = screen.getByRole("button", { name: "Filters Active filters: 1" });
    await user.click(filters);
    await user.click(screen.getByRole("button", { name: "Reset these filters" }));
    await waitFor(() => expect(router.state.location.search).toEqual({ state: "transitioning" }));
    expect(filters).toHaveFocus();
    expect(filters).toHaveAccessibleName("Filters");
    expect(screen.queryByRole("button", { name: "Reset these filters" })).toBeNull();
  });

  // Task: TASK-0321 AC-04
  it("shows the empty filter result with a reset", async () => {
    signIn();
    serveList();
    const { user, router } = renderApp(`/admin/servers?state=running&node=${OTHER_NODE}`);
    expect(
      await screen.findByRole("heading", { name: "No server matches these filters." }),
    ).toBeInTheDocument();
    expect(
      screen
        .getAllByRole("status")
        .some((line) => line.textContent?.includes("No server matches these filters.")),
    ).toBe(true);
    await user.click(screen.getByRole("button", { name: "Reset filters" }));
    await waitFor(() => expect(router.state.location.search).toEqual({}));
    expect(await screen.findByRole("link", { name: "Server 1" })).toBeInTheDocument();
  });

  // Task: TASK-0321 AC-04
  it("drops malformed filters from the address", () => {
    expect(
      validateAdminServerSearch({
        q: "  lobby ",
        state: "sleeping",
        node: "node_x",
        egg: PAPER_EGG_ID,
        owner: "usr_bad",
      }),
    ).toEqual({ q: "lobby", egg: PAPER_EGG_ID });
  });
});

describe("/admin/servers row menu (TASK-0321)", () => {
  // The row's link lies over the ID, so the menu is the way to copy it.
  it("copies the full server ID from the row menu", async () => {
    signIn();
    serveList();
    const { user } = renderApp("/admin/servers");
    await user.click(await screen.findByRole("button", { name: "Actions for Server 3" }));
    await user.click(await screen.findByRole("menuitem", { name: "Copy the server ID" }));
    expect(await screen.findByText("Copied")).toBeInTheDocument();
    expect(await window.navigator.clipboard.readText()).toBe("srv_01jd0000000000000000000003");
  });

  // Task: TASK-0321 AC-01
  it("edits a server from its row with the admin details form", async () => {
    signIn();
    serveList();
    const edited = makeAdminServer({
      server: makeServer({ id: "srv_01jd0000000000000000000003", name: "Server 3" }),
    });
    const patches: unknown[] = [];
    network.use(
      onGet("/api/application/servers/{server_id}", () => json(edited)),
      onPatch("/api/application/servers/{server_id}/details", async ({ request }) => {
        const body = await request.json();
        patches.push(body);
        if (body.name !== undefined) edited.server.name = body.name;
        return json({
          id: edited.server.id,
          name: body.name ?? edited.server.name,
          description: edited.server.description ?? "",
          external_id: null,
          owner_id: edited.server.owner_id,
        });
      }),
    );
    const { user } = renderApp("/admin/servers");
    const menu = await screen.findByRole("button", { name: "Actions for Server 3" });
    await user.click(menu);
    // Task: TASK-0435 AC-01: straight to the merged page's admin sections.
    expect(await screen.findByRole("menuitem", { name: "Open admin settings" })).toHaveAttribute(
      "href",
      "/servers/srv_01jd0000000000000000000003/settings#server-admin",
    );
    expect(screen.getByRole("menuitem", { name: "Open console" })).toHaveAttribute(
      "href",
      "/servers/srv_01jd0000000000000000000003",
    );
    await user.click(screen.getByRole("menuitem", { name: "Edit" }));
    const sheet = await screen.findByRole("dialog", { name: "Edit Server 3" });
    const name = await within(sheet).findByLabelText("Name");
    await user.clear(name);
    await user.type(name, "Survival");
    await user.click(within(sheet).getByRole("button", { name: "Save details" }));
    expect(await within(sheet).findByText("Details saved.")).toBeInTheDocument();
    expect(patches).toEqual([{ name: "Survival" }]);
    // Saved: closing does not ask, and the focus returns to the row's menu.
    const confirm = vi.spyOn(window, "confirm");
    await user.click(within(sheet).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(confirm).not.toHaveBeenCalled();
    await waitFor(() => expect(menu).toHaveFocus());
  });

  // Task: TASK-0321 AC-01
  it("asks before it drops unsaved changes, like the page form", async () => {
    signIn();
    serveList();
    network.use(
      onGet("/api/application/servers/{server_id}", () =>
        json(
          makeAdminServer({
            server: makeServer({ id: "srv_01jd0000000000000000000001", name: "Server 1" }),
          }),
        ),
      ),
    );
    const { user } = renderApp("/admin/servers");
    await user.click(await screen.findByRole("button", { name: "Actions for Server 1" }));
    await user.click(await screen.findByRole("menuitem", { name: "Edit" }));
    const sheet = await screen.findByRole("dialog", { name: "Edit Server 1" });
    await user.type(await within(sheet).findByLabelText("Name"), " renamed");
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    await user.keyboard("{Escape}");
    expect(confirm).toHaveBeenCalledWith("Discard your unsaved changes?");
    expect(screen.getByRole("dialog", { name: "Edit Server 1" })).toBeInTheDocument();
  });

  // Task: TASK-0333 AC-01
  it("closes without asking right after saving, while the saved server reloads", async () => {
    signIn();
    serveList();
    const loaded = makeAdminServer({
      server: makeServer({ id: "srv_01jd0000000000000000000001", name: "Server 1" }),
    });
    let reads = 0;
    let releaseReload: () => void = () => undefined;
    network.use(
      onGet("/api/application/servers/{server_id}", async () => {
        reads += 1;
        // The read after the save waits, like a slow panel.
        if (reads > 1) await new Promise<void>((resolve) => (releaseReload = resolve));
        return json(loaded);
      }),
      onPatch("/api/application/servers/{server_id}/details", async ({ request }) => {
        const body = await request.json();
        return json({
          id: loaded.server.id,
          name: body.name ?? loaded.server.name,
          description: "",
          external_id: null,
          owner_id: loaded.server.owner_id,
        });
      }),
    );
    const { user } = renderApp("/admin/servers");
    await user.click(await screen.findByRole("button", { name: "Actions for Server 1" }));
    await user.click(await screen.findByRole("menuitem", { name: "Edit" }));
    const sheet = await screen.findByRole("dialog", { name: "Edit Server 1" });
    await user.type(await within(sheet).findByLabelText("Name"), " renamed");
    await user.click(within(sheet).getByRole("button", { name: "Save details" }));
    expect(await within(sheet).findByText("Details saved.")).toBeInTheDocument();
    await waitFor(() => expect(reads).toBe(2));
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(confirm).not.toHaveBeenCalled();
    releaseReload();
  });

  // Task: TASK-0321 AC-01
  // TASK-0432 AC-06: a short list is the same table (coordinator approval 2026-12-05).
  it("puts the same menu on the row of a short list", async () => {
    signIn();
    serveList([makeAdminServerListItem({ id: "srv_01jd0000000000000000000001", name: "Lobby" })]);
    network.use(
      onGet("/api/application/servers/{server_id}", () =>
        json(makeAdminServer({ server: makeServer({ name: "Lobby" }) })),
      ),
    );
    const { user } = renderApp("/admin/servers");
    const row = (await screen.findByRole("link", { name: "Lobby" })).closest("tr");
    const menu = within(row as HTMLElement).getByRole("button", { name: "Actions for Lobby" });
    await user.click(menu);
    await user.click(await screen.findByRole("menuitem", { name: "Edit" }));
    expect(await screen.findByRole("dialog", { name: "Edit Lobby" })).toBeInTheDocument();
  });

  // Task: TASK-0321 AC-01
  it("offers neither edit nor console for a server being deleted", async () => {
    signIn();
    serveList([
      ...items().slice(0, 4),
      makeAdminServerListItem({
        id: "srv_01jd0000000000000000000009",
        name: "Leaving",
        deletion_state: "pending",
      }),
    ]);
    const { user } = renderApp("/admin/servers");
    await user.click(await screen.findByRole("button", { name: "Actions for Leaving" }));
    expect(
      await screen.findByRole("menuitem", { name: "Open admin settings" }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: "Edit" })).toBeNull();
    expect(screen.queryByRole("menuitem", { name: "Open console" })).toBeNull();
  });
});
