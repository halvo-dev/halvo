import { act, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { dropStart, noteStart, peekStart } from "@/features/console/power-intent";
import { serverKeys } from "@/features/servers/server-queries";
import type { Server } from "@/lib/api";
import { makeConsoleToken, makeServer } from "@/mocks/fixtures";
import { json, onGet, onPost } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { FakeWebSocket } from "@/test/fake-websocket";
import { server } from "@/test/msw";

// TASK-0442 "Erstes Licht" in the console head: the same gesture as the
// server list row, only after this viewer's own start (power-intent.ts).

const SERVER_ID = "srv_01jd0000000000000000000001";

async function openConsole() {
  signIn();
  server.use(
    onGet("/api/client/servers/{server_id}", () => json(makeServer({ runtime_state: "offline" }))),
    onPost("/api/client/servers/{server_id}/console-token", () => json(makeConsoleToken())),
  );
  renderApp(`/servers/${SERVER_ID}`);
  await screen.findByRole("heading", { name: "Console" });
  await waitFor(() => expect(FakeWebSocket.instances.length).toBeGreaterThan(0));
  const ws = FakeWebSocket.latest();
  act(() => {
    ws.open();
    ws.receive({
      type: "auth_ok",
      expires_at: new Date(Date.now() + 10 * 60_000).toISOString(),
      perms: ["console.command"],
    });
    ws.receive({ type: "status", state: "starting" });
  });
  return ws;
}

function head(): HTMLElement {
  const element = document.querySelector<HTMLElement>("[data-console-header]");
  expect(element).not.toBeNull();
  return element as HTMLElement;
}

describe("console head first light (TASK-0442)", () => {
  afterEach(() => {
    dropStart(SERVER_ID);
  });

  // Task: TASK-0442 AC-01
  // Task: TASK-0442 AC-02
  // Task: TASK-0442 AC-03
  it("lights once after this viewer's start and says it once", async () => {
    const ws = await openConsole();
    noteStart(SERVER_ID);
    act(() => {
      ws.receive({ type: "status", state: "running" });
    });
    await waitFor(() => expect(head().querySelector("[data-first-light]")).not.toBeNull());
    // The words, with or without motion.
    expect(screen.getByText("Connected. Running since just now")).toHaveAttribute(
      "data-first-light-fresh",
    );
    // One live line, unchanged text, only read.
    const status = head().querySelector('[role="status"]');
    expect(status).toHaveTextContent("Connected. Server state: Running");
    expect(status).toHaveClass("sr-only");
    expect(head().querySelector("[data-first-light-fresh]")?.closest("[role=status]")).toBeNull();
    // The note is used up: a later restart by someone else stays still.
    act(() => {
      ws.receive({ type: "status", state: "offline" });
    });
    act(() => {
      ws.receive({ type: "status", state: "running" });
    });
    expect(head().querySelectorAll("[data-first-light]")).toHaveLength(1);
    expect(screen.queryByText("Connected. Running since just now")).toBeNull();
  });

  // Task: TASK-0442 AC-01
  it("stays still for a start nobody here asked for", async () => {
    const ws = await openConsole();
    act(() => {
      ws.receive({ type: "status", state: "running" });
    });
    expect(await screen.findByText("Connected. Server state: Running")).not.toHaveClass("sr-only");
    expect(head().querySelector("[data-first-light]")).toBeNull();
  });
});

describe("console head after a failed start (TASK-0442 review B1)", () => {
  afterEach(() => {
    dropStart(SERVER_ID);
  });

  // Task: TASK-0442 AC-01
  it("stays still for someone else's start once the viewer's start failed", async () => {
    signIn();
    let last: Server["last_command"] = null;
    const lobby = () => makeServer({ runtime_state: "offline", last_command: last });
    server.use(
      onGet("/api/client/servers/{server_id}", () => json(lobby())),
      onPost("/api/client/servers/{server_id}/console-token", () => json(makeConsoleToken())),
      onPost("/api/client/servers/{server_id}/power", () =>
        json({ command_id: "cmd_01jd0000000000000000000009" }, 202),
      ),
    );
    const { user, queryClient } = renderApp(`/servers/${SERVER_ID}`);
    await screen.findByRole("heading", { name: "Console" });
    await waitFor(() => expect(FakeWebSocket.instances.length).toBeGreaterThan(0));
    const ws = FakeWebSocket.latest();
    act(() => {
      ws.open();
      ws.receive({
        type: "auth_ok",
        expires_at: new Date(Date.now() + 10 * 60_000).toISOString(),
        perms: ["console.command"],
      });
      ws.receive({ type: "status", state: "offline" });
    });
    await user.click(
      within(screen.getByRole("region", { name: "State and controls" })).getByRole("button", {
        name: /^Start$/,
      }),
    );
    await screen.findByText(/Start command sent/);
    const at = new Date().toISOString();
    last = {
      id: "cmd_01jd0000000000000000000009",
      action: "start",
      status: "failed",
      error_type: null,
      created_at: at,
      completed_at: at,
    };
    await queryClient.invalidateQueries({ queryKey: serverKeys.detail(SERVER_ID) });
    await waitFor(() => expect(peekStart(SERVER_ID)).toBeUndefined());
    // Another viewer starts it now.
    act(() => {
      ws.receive({ type: "status", state: "starting" });
    });
    act(() => {
      ws.receive({ type: "status", state: "running" });
    });
    expect(await screen.findByText("Connected. Server state: Running")).not.toHaveClass("sr-only");
    expect(head().querySelector("[data-first-light]")).toBeNull();
  });
});
