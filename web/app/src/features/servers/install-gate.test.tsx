import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { isServerSettling, powerBlocks } from "@/features/servers/server-queries";
import type { Server } from "@/lib/api";
import { makeLastCommand, makeNode, makeServer, makeUser, PAPER_EGG_ID } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";
const owner = makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false });

function serveOne(overrides: Partial<Server>) {
  server.use(
    onGet("/api/client/servers/{server_id}", () =>
      json(makeServer({ owner_id: owner.id, ...overrides })),
    ),
    onPost("/api/client/servers/{server_id}/console-token", () => problem("node_offline")),
  );
}

describe("power gate by install_state (SPEC-0002 § Behavior 7, AC-38)", () => {
  it.each([
    [{ install_state: "pending" }, { start: "installing" }],
    [{ install_state: "running" }, { start: "installing" }],
    [{ install_state: "failed" }, { start: "install_failed" }],
    [{ install_state: "succeeded" }, {}],
    [{ install_state: "skipped" }, {}],
    // An M1 server without the optional property counts as installed.
    [{}, {}],
    // Provisioning and the node still come first; stop is never gated by the install.
    [
      { install_state: "pending", provisioning: "pending" },
      {
        start: "provisioning_pending",
        stop: "provisioning_pending",
      },
    ],
    [
      { install_state: "failed", node_online: false },
      {
        start: "node_offline",
        stop: "node_offline",
      },
    ],
  ] as const)("%o → %o", (overrides, expected) => {
    // start and stop only; restart and kill have their own table (SPEC-0005 D31).
    const { start, stop } = powerBlocks(makeServer(overrides as Partial<Server>));
    expect({ start, stop }).toEqual(expected);
  });

  // AC: SPEC-0002 AC-38
  it("keeps polling while an install is pending or running", () => {
    expect(isServerSettling(makeServer({ install_state: "pending" }))).toBe(true);
    expect(isServerSettling(makeServer({ install_state: "running" }))).toBe(true);
    expect(isServerSettling(makeServer({ install_state: "failed" }))).toBe(false);
  });

  // AC: SPEC-0002 AC-38
  it("the owner sees the install state and why start is unavailable while installing", async () => {
    signIn(owner);
    serveOne({ install_state: "running" });
    renderApp(`/servers/${SERVER_ID}`);
    expect(await screen.findByText("Installing")).toBeInTheDocument();
    const start = screen.getByRole("button", { name: "Start" });
    expect(start).toBeDisabled();
    expect(start).toHaveAccessibleDescription(
      "The server is being installed. You can start it when the install has finished.",
    );
    // TASK-0298 (P-02): the toggle of an offline server offers Start only.
    expect(screen.queryByRole("button", { name: "Stop" })).not.toBeInTheDocument();
    // Owners get no admin link and no variable values (those are admin-only).
    expect(screen.queryByRole("link", { name: /Admin view/ })).toBeNull();
  });

  // AC: SPEC-0002 AC-38
  it("after a failed install start is disabled with the failure", async () => {
    signIn(owner);
    serveOne({ install_state: "failed", install_error_type: "urn:halvo:problem:install_timeout" });
    renderApp(`/servers/${SERVER_ID}`);
    expect(await screen.findByText("Install failed")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Start" })).toHaveAccessibleDescription(
      "The install failed, so the server cannot start: The install script took too long. You can reinstall it under Settings.",
    );
  });

  // AC: SPEC-0002 AC-38
  it("labels install and reinstall commands", async () => {
    signIn(owner);
    serveOne({
      install_state: "succeeded",
      last_command: makeLastCommand({ action: "reinstall", status: "succeeded" }),
    });
    renderApp(`/servers/${SERVER_ID}`);
    expect(await screen.findByText("Last command: Reinstall, succeeded.")).toBeInTheDocument();
  });

  // AC: SPEC-0002 AC-38
  it("explains a 409 server_installing from the panel", async () => {
    signIn(owner);
    serveOne({ install_state: "succeeded" });
    server.use(onPost("/api/client/servers/{server_id}/power", () => problem("server_installing")));
    const { user } = renderApp(`/servers/${SERVER_ID}`);
    await user.click(await screen.findByRole("button", { name: "Start" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The server is being installed. Try again when the install has finished.",
    );
  });
});

describe("M1 views tolerate both egg values (D30)", () => {
  it.each([
    [{ egg: "halvo-test-server" }],
    [{ egg: "egg_id", egg_id: PAPER_EGG_ID, install_state: "succeeded" }],
  ] as const)("server list and page render %o", async (overrides) => {
    signIn();
    server.use(
      onGet("/api/client/servers", () =>
        json({ data: [makeServer(overrides as Partial<Server>)], next_cursor: null }),
      ),
    );
    serveOne(overrides as Partial<Server>);
    const { user } = renderApp("/servers");
    await user.click(await screen.findByRole("link", { name: "Lobby" }));
    expect(await screen.findByRole("heading", { level: 1, name: "Lobby" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Start" })).toBeEnabled();
  });
});

describe("node page shows userns_remap (D29)", () => {
  it.each([
    [true, "User namespaces: remapped"],
    [false, "User namespaces: not remapped"],
    [null, "User namespaces: unknown until the daemon connects"],
  ] as const)("%s → %s", async (value, text) => {
    signIn();
    server.use(
      onGet("/api/application/nodes", () =>
        json({ data: [makeNode({ userns_remap: value })], next_cursor: null }),
      ),
    );
    renderApp("/admin/nodes");
    expect(await screen.findByText(text)).toBeInTheDocument();
  });
});
