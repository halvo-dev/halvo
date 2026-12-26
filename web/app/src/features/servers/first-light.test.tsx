import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { serverKeys } from "@/features/servers/server-queries";
import type { Server } from "@/lib/api";
import { makeResourceServer } from "@/mocks/fixtures";
import { json, onGet, onPost } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

// TASK-0442 "Erstes Licht": the server list marks the moment the viewer's own
// start brings a server up, once, and says it once.

function rowOf(name: string): HTMLElement {
  const row = screen.getByRole("link", { name }).closest("tr");
  expect(row).not.toBeNull();
  return row as HTMLElement;
}

function serve(state: () => Server["runtime_state"], access: Server["access"] = "owner") {
  const lobby = () =>
    makeResourceServer({
      access,
      runtime_state: state(),
      resources: null,
      primary_allocation: { id: "alloc_1", ip: "203.0.113.5", port: 25565, alias: null },
    });
  server.use(
    onGet("/api/client/servers", () => json({ data: [lobby()], next_cursor: null })),
    onGet("/api/client/servers/{server_id}", () => json(lobby())),
  );
}

describe("Erstes Licht in the server list (TASK-0442)", () => {
  // Task: TASK-0442 AC-01
  // Task: TASK-0442 AC-02
  // Task: TASK-0442 AC-03
  it("lights the row once after the viewer's start and announces it once", async () => {
    signIn();
    let state: Server["runtime_state"] = "offline";
    serve(() => state);
    server.use(
      onPost("/api/client/servers/{server_id}/power", () => {
        state = "starting";
        return json({ command_id: "cmd_01jd0000000000000000000009" }, 202);
      }),
    );
    const { user, queryClient } = renderApp("/servers");
    await screen.findByRole("link", { name: "Lobby" });
    expect(rowOf("Lobby").querySelector("[data-first-light]")).toBeNull();

    await user.click(
      within(screen.getByRole("group", { name: "Actions for Lobby" })).getByRole("button", {
        name: "Start",
      }),
    );
    await waitFor(() =>
      expect(rowOf("Lobby").querySelector("[data-state]")).toHaveAttribute(
        "data-state",
        "starting",
      ),
    );
    expect(rowOf("Lobby").querySelector("[data-first-light]")).toBeNull();

    state = "running";
    await waitFor(() => expect(rowOf("Lobby").querySelector("[data-first-light]")).not.toBeNull(), {
      timeout: 8_000,
    });
    const row = rowOf("Lobby");
    // AC-01: the mark settled in from its change (not a remount on first load).
    expect(row.querySelector('[data-slot="state-mark"]')).toHaveAttribute("data-changed", "");
    // AC-02: the words, with or without motion.
    expect(within(row).getByText("Running since just now")).toHaveAttribute(
      "data-first-light-fresh",
    );
    // AC-03: one live region in the row, read once; the sweep and the fresh
    // line are not live.
    // (The copy buttons' own status lines stay empty.)
    const live = [...row.querySelectorAll('[role="status"], [aria-live]')].filter(
      (node) => node.textContent !== "",
    );
    expect(live).toHaveLength(1);
    expect(live[0]).toHaveTextContent("Running now.");
    expect(live[0]).toHaveClass("sr-only");
    expect(row.querySelector("[data-first-light]")?.closest("[role=status]")).toBeNull();

    // A background refresh keeps the one line; it does not play again.
    await queryClient.invalidateQueries({ queryKey: serverKeys.list() });
    expect(rowOf("Lobby").querySelectorAll("[data-first-light]")).toHaveLength(1);
  }, 15_000);

  // Task: TASK-0442 AC-01
  it("stays still on first load and for another viewer's start", async () => {
    signIn();
    let state: Server["runtime_state"] = "offline";
    serve(() => state);
    const { queryClient } = renderApp("/servers");
    await screen.findByRole("link", { name: "Lobby" });
    state = "running";
    await queryClient.invalidateQueries({ queryKey: serverKeys.list() });
    await waitFor(() =>
      expect(rowOf("Lobby").querySelector("[data-state]")).toHaveAttribute("data-state", "running"),
    );
    expect(rowOf("Lobby").querySelector("[data-first-light]")).toBeNull();
    expect(within(rowOf("Lobby")).queryByText("Running since just now")).toBeNull();
    expect(rowOf("Lobby").querySelector('[data-slot="state-mark"]')).toHaveAttribute(
      "data-changed",
      "",
    );
  });

  // Task: TASK-0442 AC-04
  it("separates egg and node with a spaced dot", async () => {
    signIn();
    // A subuser row: the facts are the egg and the access word.
    serve(() => "running", "subuser");
    renderApp("/servers");
    await screen.findByRole("link", { name: "Lobby" });
    const meta = rowOf("Lobby").querySelector("[data-row-meta]");
    // Plain text: the font's symbols face draws the dot with its advance
    // (styles.css, U+00B7), so no separator element is needed. The only
    // children are the hooks of the access word (TASK-0484, data-row-access)
    // and of the uptime, which stands here where its column is hidden.
    expect(meta?.textContent).toMatch(/^\S.* · \S/);
    const hooks = Array.from(meta?.children ?? []);
    expect(hooks).toHaveLength(2);
    expect(hooks[0]).toHaveAttribute("data-row-access", "subuser");
    expect(hooks[1]).toHaveAttribute("data-row-uptime");
  });
});

describe("Erstes Licht ownership and later feedback (TASK-0442 review)", () => {
  // Task: TASK-0442 AC-01
  it("does not light for someone else's start after the viewer's start failed (B1)", async () => {
    signIn();
    let state: Server["runtime_state"] = "offline";
    let last: Server["last_command"] = null;
    const lobby = () =>
      makeResourceServer({ runtime_state: state, last_command: last, resources: null });
    server.use(
      onGet("/api/client/servers", () => json({ data: [lobby()], next_cursor: null })),
      onGet("/api/client/servers/{server_id}", () => json(lobby())),
      onPost("/api/client/servers/{server_id}/power", () =>
        json({ command_id: "cmd_01jd0000000000000000000009" }, 202),
      ),
    );
    const { user, queryClient } = renderApp("/servers");
    await screen.findByRole("link", { name: "Lobby" });
    await user.click(
      within(screen.getByRole("group", { name: "Actions for Lobby" })).getByRole("button", {
        name: "Start",
      }),
    );
    await screen.findByText("Start command sent …");
    const at = new Date().toISOString();
    last = {
      id: "cmd_01jd0000000000000000000009",
      action: "start",
      status: "failed",
      error_type: null,
      created_at: at,
      completed_at: at,
    };
    await queryClient.invalidateQueries({ queryKey: serverKeys.list() });
    await waitFor(() =>
      expect(rowOf("Lobby").querySelector('[data-power-status="failed"]')).not.toBeNull(),
    );
    // Another viewer starts it now.
    state = "running";
    await queryClient.invalidateQueries({ queryKey: serverKeys.list() });
    await waitFor(() =>
      expect(rowOf("Lobby").querySelector("[data-state]")).toHaveAttribute("data-state", "running"),
    );
    expect(rowOf("Lobby").querySelector("[data-first-light]")).toBeNull();
    expect(within(rowOf("Lobby")).queryByText("Running since just now")).toBeNull();
  });

  // Task: TASK-0442 AC-03
  it("shows the feedback of a later stop again after the first light (S1)", async () => {
    signIn();
    let state: Server["runtime_state"] = "offline";
    serve(() => state);
    server.use(
      onPost("/api/client/servers/{server_id}/power", () =>
        json({ command_id: "cmd_01jd0000000000000000000009" }, 202),
      ),
    );
    const { user, queryClient } = renderApp("/servers");
    await screen.findByRole("link", { name: "Lobby" });
    const group = () => within(screen.getByRole("group", { name: "Actions for Lobby" }));
    await user.click(group().getByRole("button", { name: "Start" }));
    await screen.findByText("Start command sent …");
    state = "running";
    await queryClient.invalidateQueries({ queryKey: serverKeys.list() });
    await screen.findByText("Running since just now");
    // The start's result is carried by the fresh words: read, not shown.
    expect(screen.getByText("Running now.")).toHaveClass("sr-only");
    await waitFor(() =>
      expect(group().getByRole("button", { name: "Stop" })).not.toHaveAttribute("aria-disabled"),
    );
    await user.click(group().getByRole("button", { name: "Stop" }));
    const status = await screen.findByText(/Sending the stop command …|Stop command sent …/);
    expect(status).not.toHaveClass("sr-only");
  });
});
