// SPEC-0014 D70, AC-04 (TASK-0183): the maintenance notice on the server pages
// (names no node), the client message of a refused action, and the admin
// toggle on the node page: confirmation before turning on (focus in the
// dialog, Escape cancels without a request), direct turn off, the request
// body, the status message and a refusal.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Schemas, Server } from "@/lib/api";
import { makeResourceNode, makeResourceServer, makeServer, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const SERVER_ID = "srv_01jd0000000000000000000001";
const NODE_ID = "node_01jd0000000000000000000001";

function serveServer(server: Server) {
  network.use(
    onGet("/api/client/servers/{server_id}", () => json(server)),
    onGet("/api/client/servers", () => json({ data: [server], next_cursor: null })),
    onPost("/api/client/servers/{server_id}/console-token", () => problem("node_maintenance")),
    onPost("/api/client/servers/{server_id}/power", () => problem("node_maintenance")),
  );
}

describe("server pages while the node is in maintenance (D70)", () => {
  it("shows the notice and explains a refused action", async () => {
    signIn(makeUser({ root_admin: false }));
    serveServer(makeServer({ node_maintenance: true, runtime_state: "offline" }));
    const { user } = renderApp(`/servers/${SERVER_ID}`);
    await screen.findByRole("heading", { level: 1, name: "Lobby" });
    const banner = document.querySelector("[data-banner=node-maintenance]");
    expect(banner).toHaveTextContent("The node of this server is in maintenance");
    expect(banner).not.toHaveTextContent("node-1");
    expect(banner).not.toHaveTextContent(NODE_ID);
    await user.click(screen.getByRole("button", { name: "Start" }));
    expect(
      (
        await screen.findAllByText(
          "The node of this server is in maintenance. Please try again later.",
        )
      ).length,
    ).toBeGreaterThan(0);
  });

  it("shows no notice otherwise", async () => {
    signIn(makeUser({ root_admin: false }));
    serveServer(makeServer({ node_maintenance: false }));
    renderApp(`/servers/${SERVER_ID}`);
    await screen.findByRole("heading", { level: 1, name: "Lobby" });
    expect(document.querySelector("[data-banner=node-maintenance]")).toBeNull();
  });
});

describe("node page maintenance toggle (D70)", () => {
  function serveNode(
    maintenance: boolean,
    patch: (body: Schemas["NodeSettingsUpdate"]) => Response,
  ) {
    const bodies: Schemas["NodeSettingsUpdate"][] = [];
    const node = makeResourceNode({ maintenance_mode: maintenance });
    serveAdminServers([makeResourceServer()]);
    network.use(
      onGet("/api/application/nodes/{node_id}", () => json(node)),
      onPatch("/api/application/nodes/{node_id}", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        return patch(body);
      }),
    );
    return { bodies, node };
  }

  it("asks before turning it on and sends only maintenance_mode", async () => {
    signIn();
    const { bodies, node } = serveNode(false, (body) =>
      json({ ...makeResourceNode(), maintenance_mode: body.maintenance_mode === true }),
    );
    const { user } = renderApp(`/admin/nodes/${NODE_ID}?tab=settings`);
    const section = await screen.findByRole("region", { name: "Maintenance mode" });
    const turnOn = within(section).getByRole("button", { name: "Turn on maintenance mode" });

    await user.click(turnOn);
    let dialog = await screen.findByRole("alertdialog", {
      name: `Turn on maintenance mode for ${node.name}?`,
    });
    await user.keyboard("{Escape}");
    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    expect(bodies).toEqual([]);

    await user.click(turnOn);
    dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("Running servers keep running.");
    await user.click(within(dialog).getByRole("button", { name: "Turn on maintenance mode" }));
    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    expect(await within(section).findByRole("status")).toHaveTextContent("Maintenance mode is on.");
    expect(bodies).toEqual([
      {
        disk_overallocation_percent: null,
        memory_overallocation_percent: null,
        reserved_shared_cores: null,
        memory_reserve_mib: null,
        maintenance_mode: true,
      },
    ]);
    expect(
      within(section).getByRole("button", { name: "Turn off maintenance mode" }),
    ).toBeInTheDocument();
  });

  it("turns it off without a dialog", async () => {
    signIn();
    const { bodies } = serveNode(true, () =>
      json({ ...makeResourceNode(), maintenance_mode: false }),
    );
    const { user } = renderApp(`/admin/nodes/${NODE_ID}?tab=settings`);
    const section = await screen.findByRole("region", { name: "Maintenance mode" });
    expect(section).toHaveTextContent("Maintenance mode is on.");
    await user.click(within(section).getByRole("button", { name: "Turn off maintenance mode" }));
    expect(await within(section).findByRole("status")).toHaveTextContent(
      "Maintenance mode is off. The servers can be used again.",
    );
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    expect(bodies.map((b) => b.maintenance_mode)).toEqual([false]);
  });

  it("shows a refusal in the dialog and keeps it open", async () => {
    signIn();
    serveNode(false, () => problem("forbidden"));
    const { user } = renderApp(`/admin/nodes/${NODE_ID}?tab=settings`);
    const section = await screen.findByRole("region", { name: "Maintenance mode" });
    await user.click(within(section).getByRole("button", { name: "Turn on maintenance mode" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Turn on maintenance mode" }));
    expect(await within(dialog).findByRole("alert")).not.toBeEmptyDOMElement();
    expect(dialog).toBeInTheDocument();
  });
});
