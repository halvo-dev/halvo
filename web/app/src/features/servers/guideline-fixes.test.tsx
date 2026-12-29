// Fixes of the web-design-guidelines review of TASK-0045: search and filter in
// the URL, the unsaved-changes guard, one hit target per checkbox, focus on the
// first error, and a clear answer to a save without changes.
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  makeAdminServer,
  makeAllocation,
  makeEggRecord,
  makeResourceNode,
  makeServer,
  makeServerAllocation,
} from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { clientServerFor } from "@/mocks/merged-server-page";
import { renderApp, signIn } from "@/test/app";
import { serveEggs } from "@/test/eggs";
import { server as network } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const SERVER_ID = "srv_01jd0000000000000000000001";
const NODE_ID = "node_01jd0000000000000000000001";

afterEach(() => {
  vi.restoreAllMocks();
});

describe("search and filter state in the URL", () => {
  it("writes the admin server search to ?q= and reads it on load", async () => {
    signIn();
    serveAdminServers([
      makeServer(),
      makeServer({ id: "srv_01jd0000000000000000000002", name: "Survival" }),
    ]);
    const { user, router } = renderApp("/admin/servers?q=surv");
    expect(await screen.findByRole("link", { name: "Survival" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Lobby" })).toBeNull();
    expect(screen.getByLabelText("Search servers")).toHaveValue("surv");
    await user.clear(screen.getByLabelText("Search servers"));
    await user.type(screen.getByLabelText("Search servers"), "lob");
    await user.click(screen.getByRole("button", { name: "Search" }));
    await waitFor(() => expect(router.state.location.search).toEqual({ q: "lob" }));
    expect(await screen.findByRole("link", { name: "Lobby" })).toBeInTheDocument();
  });

  // The tab also asks for the list without a filter, for the range card, and
  // either request can come first. Each answer has a port of its own, so the
  // row in the table names the request that the visible list comes from.
  // Task: TASK-0741 AC-01
  it("reads the node allocation filter from the URL", async () => {
    signIn();
    const asked = new Map<string, URLSearchParams>();
    network.use(
      onGet("/api/application/nodes/{node_id}", () => json(makeResourceNode())),
      onGet("/api/application/nodes/{node_id}/allocations", ({ request }) => {
        const port = 30_000 + asked.size;
        asked.set(`203.0.113.5:${port}`, new URL(request.url).searchParams);
        return json({ data: [makeAllocation({ port })], next_cursor: null });
      }),
    );
    renderApp(`/admin/nodes/${NODE_ID}/allocations?assigned=free&port=25565`);
    const table = await screen.findByRole("table", { name: "Ports of node-1" });
    expect(screen.getByLabelText("Show")).toHaveValue("free");
    expect(screen.getByLabelText("Port")).toHaveValue("25565");
    const row = await within(table).findByRole("rowheader", { name: /^203\.0\.113\.5:3\d+$/ });
    const shown = asked.get(row.textContent ?? "");
    expect(shown?.get("assigned")).toBe("false");
    expect(shown?.get("port")).toBe("25565");
  });
});

describe("unsaved changes", () => {
  it("asks before leaving the settings form and says when nothing changed", async () => {
    signIn();
    network.use(onGet("/api/client/servers/{server_id}", () => json(makeServer())));
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    const { user, router } = renderApp(`/servers/${SERVER_ID}/settings`);
    const name = await screen.findByLabelText("Name");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("Nothing to save: nothing was changed.")).toBeInTheDocument();
    await user.type(name, " 2");
    await user.click(screen.getByRole("link", { name: "Overview" }));
    expect(confirm).toHaveBeenCalledWith("Discard your unsaved changes?");
    expect(router.state.location.pathname).toBe(`/servers/${SERVER_ID}/settings`);
    confirm.mockReturnValue(true);
    await user.click(screen.getByRole("link", { name: "Overview" }));
    await waitFor(() => expect(router.state.location.pathname).toBe(`/servers/${SERVER_ID}`));
  });
});

describe("hit targets and focus", () => {
  it("toggles a permission by its text and focuses the first refused key", async () => {
    signIn();
    network.use(
      onGet("/api/client/servers/{server_id}", () => json(makeServer())),
      onGet("/api/client/servers/{server_id}/subusers", () => json({ data: [] })),
      onPost("/api/client/servers/{server_id}/subusers", () =>
        problem("forbidden", { errors: [{ pointer: "/permissions/0", code: "forbidden" }] }),
      ),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/subusers`);
    await user.click(await screen.findByRole("button", { name: "Invite a subuser" }));
    const dialog = await screen.findByRole("dialog");
    const box = within(dialog).getByRole("checkbox", { name: "Read the server console." });
    // The description text is part of the same hit target.
    await user.click(within(dialog).getByText("Read the server console."));
    expect(box).toBeChecked();
    await user.type(within(dialog).getByLabelText("Email address"), "a@example.com");
    await user.click(within(dialog).getByRole("button", { name: "Invite" }));
    await waitFor(() => expect(box).toHaveFocus());
  });

  it("focuses an invalid allocation limit and toggles force by its label", async () => {
    signIn();
    const base = makeAdminServer();
    network.use(
      onGet("/api/application/servers/{server_id}", () =>
        json(
          makeAdminServer({
            server: { ...base.server, generation: 3 },
            allocations: [makeServerAllocation()],
            allocation_limit: null,
            force_outgoing_ip: false,
            deletion: null,
            generation: 3,
          }),
        ),
      ),
      onGet("/api/application/nodes/{node_id}/allocations", () =>
        json({ data: [], next_cursor: null }),
      ),
      // TASK-0435: the merged server page reads the server and its ports through the client API too.
      clientServerFor(makeAdminServer({ server: { ...base.server, generation: 3 } })),
      onGet("/api/client/servers/{server_id}/allocations", () => json({ data: [] })),
    );
    serveEggs([makeEggRecord()]);
    const { user } = renderApp(`/servers/${SERVER_ID}/network`);
    const section = await screen.findByRole("region", { name: "Allocations" });
    const force = within(section).getByRole("checkbox", { name: "Force the outgoing IP" });
    await user.click(within(section).getByText("Force the outgoing IP"));
    expect(force).toBeChecked();
    await user.click(force);
    const limit = within(section).getByLabelText("Allocation limit for the owner");
    await user.type(limit, "500");
    await user.click(within(section).getByRole("button", { name: "Save allocations" }));
    await waitFor(() => expect(limit).toHaveFocus());
    expect(limit).toHaveAttribute("aria-invalid", "true");
  });
});
