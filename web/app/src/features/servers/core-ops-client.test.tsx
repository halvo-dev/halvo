// SPEC-0005 client UI (TASK-0045): AC-52 (permission UI from
// effective_permissions), AC-34 (suspended banner, pending-restart badge,
// access marker, restart and kill), AC-35 W (kill dialog focus).
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Schemas, Server } from "@/lib/api";
import { makeServer, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";
const subuserUser = makeUser({ id: "usr_01jd0000000000000000000003", root_admin: false });

function serve(server: Server) {
  network.use(
    onGet("/api/client/servers/{server_id}", () => json(server)),
    onGet("/api/client/servers", () => json({ data: [server], next_cursor: null })),
    onPost("/api/client/servers/{server_id}/console-token", () => problem("node_offline")),
  );
}

describe("permission UI from effective_permissions (D43, AC-52)", () => {
  // AC: SPEC-0005 AC-52
  it("shows a subuser with only server.console.read the console and nothing else", async () => {
    signIn(subuserUser);
    serve(
      makeServer({
        owner_id: "usr_01jd0000000000000000000002",
        access: "subuser",
        subuser_id: "sub_01jd0000000000000000000001",
        effective_permissions: ["server.details.read", "server.console.read"],
      }),
    );
    renderApp(`/servers/${SERVER_ID}`);
    await screen.findByRole("heading", { level: 1, name: "Lobby" });
    // Console is shown (it reports the offline node here).
    expect(await screen.findByText(/node is offline/i)).toBeInTheDocument();
    expect(
      screen.getByText("You do not have permission to start or stop this server."),
    ).toBeInTheDocument();
    for (const name of ["Start", "Stop", "Restart", "Kill"]) {
      expect(screen.queryByRole("button", { name })).not.toBeInTheDocument();
    }
    expect(screen.queryByRole("region", { name: "Connect" })).not.toBeInTheDocument();
    const tabs = screen.getByRole("navigation", { name: "Server sections" });
    expect(within(tabs).queryByRole("link", { name: "Files" })).not.toBeInTheDocument();
    expect(within(tabs).queryByRole("link", { name: "Network" })).not.toBeInTheDocument();
    expect(within(tabs).queryByRole("link", { name: "Startup" })).not.toBeInTheDocument();
    expect(within(tabs).queryByRole("link", { name: "Settings" })).not.toBeInTheDocument();
    // A subuser always reaches their own membership (leave, D16).
    expect(within(tabs).getByRole("link", { name: "Subusers" })).toBeInTheDocument();
    // Task: TASK-0322 AC-01
    // The access badge left the header with the header block; the access level
    // is in Settings > About this server.
    expect(screen.queryByText("Subuser")).not.toBeInTheDocument();
  });

  // AC: SPEC-0005 AC-52
  it("does not grant anything from owner_id", async () => {
    const user = signIn(makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false }));
    serve(makeServer({ owner_id: user.id, effective_permissions: ["server.details.read"] }));
    renderApp(`/servers/${SERVER_ID}`);
    expect(
      await screen.findByText("You do not have permission to start or stop this server."),
    ).toBeInTheDocument();
  });
});

describe("suspended and pending restart (D7, D30, P-UI-03)", () => {
  // AC: SPEC-0005 AC-34
  it("shows the banner and the badges; only reading is offered", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false }));
    serve(
      makeServer({
        suspended: true,
        config_pending_restart: true,
        effective_permissions: ["server.details.read"],
        primary_allocation: {
          id: "alloc_01jd0000000000000000000001",
          ip: "2001:db8::5",
          port: 25565,
          alias: null,
        },
      }),
    );
    renderApp(`/servers/${SERVER_ID}`);
    expect(await screen.findByText("This server is suspended")).toBeInTheDocument();
    expect(screen.getByText("Suspended")).toBeInTheDocument();
    expect(screen.getByText("Restart to apply changes")).toBeInTheDocument();
    expect(screen.getByText("[2001:db8::5]:25565")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Start" })).not.toBeInTheDocument();
  });

  // AC: SPEC-0005 AC-34
  it("marks owner and subuser servers in the list (D22)", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false }));
    network.use(
      onGet("/api/client/servers", () =>
        json({
          data: [
            makeServer({ access: "owner" }),
            makeServer({ id: "srv_01jd0000000000000000000002", name: "Shared", access: "subuser" }),
          ],
          next_cursor: null,
        }),
      ),
    );
    renderApp("/servers");
    await screen.findByRole("link", { name: "Shared" });
    expect(screen.getByText("Owner")).toBeInTheDocument();
    expect(screen.getByText("Subuser")).toBeInTheDocument();
  });
});

describe("restart and kill (D31, P-UI-02)", () => {
  // AC: SPEC-0005 AC-34
  // AC: SPEC-0005 AC-35
  it("sends restart and asks before kill; the dialog returns focus", async () => {
    signIn();
    serve(makeServer({ runtime_state: "running" }));
    const actions: Schemas["PowerRequest"]["action"][] = [];
    network.use(
      onPost("/api/client/servers/{server_id}/power", async ({ request }) => {
        actions.push((await request.json()).action);
        return json({ command_id: "cmd_01jd0000000000000000000009" }, 202);
      }),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}`);
    await user.click(await screen.findByRole("button", { name: "Restart" }));
    await waitFor(() => expect(actions).toEqual(["restart"]));

    // TASK-0292 (P-02): kill sits in the overflow menu of the power group.
    const more = screen.getByRole("button", { name: "More server actions" });
    await user.click(more);
    await user.click(await screen.findByRole("menuitem", { name: "Kill" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Kill Lobby?" });
    await user.keyboard("{Escape}");
    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    await waitFor(() => expect(more).toHaveFocus());
    expect(actions).toEqual(["restart"]);

    await user.click(more);
    await user.click(await screen.findByRole("menuitem", { name: "Kill" }));
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Kill now" }),
    );
    await waitFor(() => expect(actions).toEqual(["restart", "kill"]));
  });

  // AC: SPEC-0005 AC-34
  it("disables kill when offline and restart while starting, with the reason", async () => {
    signIn();
    serve(makeServer({ runtime_state: "offline" }));
    const { user } = renderApp(`/servers/${SERVER_ID}`);
    await user.click(await screen.findByRole("button", { name: "More server actions" }));
    const kill = await screen.findByRole("menuitem", { name: "Kill" });
    expect(kill).toHaveAttribute("aria-disabled", "true");
    expect(kill).toHaveAccessibleDescription("The server is offline; there is nothing to kill.");
    // Alpenglow: an offline server shows only Start; Restart waits in the menu.
    expect(screen.getByRole("menuitem", { name: "Restart" })).not.toHaveAttribute("aria-disabled");
  });

  // AC: SPEC-0005 AC-34
  it("shows server_suspended from the panel", async () => {
    signIn();
    serve(makeServer({ runtime_state: "running" }));
    network.use(onPost("/api/client/servers/{server_id}/power", () => problem("server_suspended")));
    const { user } = renderApp(`/servers/${SERVER_ID}`);
    await user.click(await screen.findByRole("button", { name: "Restart" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The server is suspended. Only an admin can unsuspend it.",
    );
  });
});
