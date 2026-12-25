import { act, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { dropStart, noteStart, peekStart } from "@/features/console/power-intent";
import { serverKeys } from "@/features/servers/server-queries";
import type { Server } from "@/lib/api";
import { makeConsoleToken, makeResourceServer, makeServer } from "@/mocks/fixtures";
import { json, onGet, onPost } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { FakeWebSocket } from "@/test/fake-websocket";
import { server } from "@/test/msw";

// TASK-0442 "Erstes Licht" in the console head: the same gesture as the
// server list row, only after this viewer's own start (power-intent.ts).

const SERVER_ID = "srv_01jd0000000000000000000001";

let current: Server;

async function openConsole() {
  signIn();
  current = makeServer({ runtime_state: "offline" });
  server.use(
    onGet("/api/client/servers/{server_id}", () => json(current)),
    onPost("/api/client/servers/{server_id}/console-token", () => json(makeConsoleToken())),
  );
  const { queryClient } = renderApp(`/servers/${SERVER_ID}`);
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
  return { ws, queryClient };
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
    const { ws, queryClient } = await openConsole();
    noteStart(SERVER_ID);
    act(() => {
      ws.receive({ type: "status", state: "running" });
    });
    await waitFor(() => expect(head().querySelector("[data-first-light]")).not.toBeNull());
    // The stream has one live line before, during and after the animation.
    const status = head().querySelector('[role="status"]');
    expect(status).toHaveTextContent("Connected");
    expect(status).toHaveAttribute("data-first-light-fresh");
    expect(head().querySelectorAll('[role="status"]')).toHaveLength(1);
    // The words of the start, with or without motion: the pill in the page's
    // header announces the state and the uptime beside it says since when.
    const base = makeResourceServer().applied_resources;
    if (base == null) throw new Error("Missing applied resources fixture");
    current = {
      ...current,
      runtime_state: "running",
      applied_resources: {
        ...base,
        container: { id: "c0ffee0123456789", started_at: new Date().toISOString() },
      },
    };
    await act(() => queryClient.invalidateQueries({ queryKey: serverKeys.detail(SERVER_ID) }));
    const badges = document.querySelector<HTMLElement>("[data-header-badges]");
    expect(badges).not.toBeNull();
    await waitFor(() =>
      expect(badges?.querySelector("[data-process-state][aria-live=polite]")).toHaveTextContent(
        "Running",
      ),
    );
    expect(badges?.querySelector("[data-fact=uptime]")).toHaveTextContent("since just now");
    // The note is used up: a later restart by someone else stays still.
    act(() => {
      ws.receive({ type: "status", state: "offline" });
    });
    act(() => {
      ws.receive({ type: "status", state: "running" });
    });
    expect(head().querySelectorAll("[data-first-light]")).toHaveLength(1);
    expect(head().querySelector("[data-first-light-fresh]")).toBeNull();
  });

  // Task: TASK-0442 AC-01
  it("stays still for a start nobody here asked for", async () => {
    const { ws } = await openConsole();
    act(() => {
      ws.receive({ type: "status", state: "running" });
    });
    expect(await screen.findByText("Connected")).not.toHaveClass("sr-only");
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
    expect(await screen.findByText("Connected")).not.toHaveClass("sr-only");
    expect(head().querySelector("[data-first-light]")).toBeNull();
  });
});
