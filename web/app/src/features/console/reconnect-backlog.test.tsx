// Audit WEB-09 (TASK-0230): the daemon sends the backlog (console: the last
// ≤ 500 lines; install stream: the whole install output) on every new
// connection (SPEC-0001 § 6.3, console.schema.json). A reconnect replaces the
// terminal content with it instead of appending it a second time; a token
// refresh on the same connection gets no backlog and keeps the content.
import { act, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { makeConsoleToken, makeServer } from "@/mocks/fixtures";
import { json, onGet, onPost } from "@/mocks/http";
import { createMockPanel } from "@/mocks/panel";
import { renderApp, signIn } from "@/test/app";
import { FakeTerminal } from "@/test/fake-terminal";
import { FakeWebSocket } from "@/test/fake-websocket";
import { server } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";

function terminal(): FakeTerminal {
  const instance = FakeTerminal.instances.find((candidate) => !candidate.disposed);
  if (instance === undefined) throw new Error("No open terminal");
  return instance;
}

function authenticate(socket: FakeWebSocket) {
  socket.receive({
    type: "auth_ok",
    expires_at: new Date(Date.now() + 10 * 60_000).toISOString(),
    perms: [],
  });
}

function occurrences(text: string, line: string): number {
  return text.split(line).length - 1;
}

describe("console backlog after a reconnect (audit WEB-09)", () => {
  async function openConsole() {
    signIn();
    server.use(
      onGet("/api/client/servers/{server_id}", () =>
        json(makeServer({ runtime_state: "running" })),
      ),
      onPost("/api/client/servers/{server_id}/console-token", () => json(makeConsoleToken())),
    );
    renderApp(`/servers/${SERVER_ID}`);
    await screen.findByRole("heading", { name: "Console" });
    await waitFor(() => expect(FakeWebSocket.instances.length).toBeGreaterThan(0));
    const ws = FakeWebSocket.latest();
    act(() => {
      ws.open();
      authenticate(ws);
      ws.receive({ type: "status", state: "running" });
      ws.receive({ type: "output", lines: ["Server started", "Said hello"] });
    });
    await waitFor(() => expect(terminal().text).toContain("Said hello"));
    return ws;
  }

  it("shows the backlog once after a network close", async () => {
    const first = await openConsole();
    act(() => first.serverClose(1006));
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(2), { timeout: 3000 });
    const second = FakeWebSocket.latest();
    act(() => {
      second.open();
      authenticate(second);
      second.receive({ type: "status", state: "running" });
      second.receive({ type: "output", lines: ["Server started", "Said hello"] });
      second.receive({ type: "output", lines: ["Live line"] });
    });
    expect(occurrences(terminal().text, "Server started")).toBe(1);
    expect(occurrences(terminal().text, "Said hello")).toBe(1);
    expect(terminal().text).toContain("Live line");
  });

  it("keeps the output when the token is refreshed on the same connection", async () => {
    const ws = await openConsole();
    act(() => {
      authenticate(ws);
      ws.receive({ type: "output", lines: ["After refresh"] });
    });
    expect(occurrences(terminal().text, "Server started")).toBe(1);
    expect(terminal().text).toContain("After refresh");
  });
});

describe("install output after a reconnect (audit WEB-09)", () => {
  beforeEach(() => {
    window.history.replaceState(null, "", "/?mock=parity");
    server.use(...createMockPanel().handlers);
  });
  afterEach(() => window.history.replaceState(null, "", "/"));

  it("shows the install output once after a network close", async () => {
    const { user } = renderApp(`/admin/servers/${SERVER_ID}`);
    await user.click(await screen.findByRole("button", { name: "Follow the install output" }));
    await waitFor(() => expect(FakeWebSocket.instances.length).toBeGreaterThan(0));
    const first = FakeWebSocket.latest();
    const backlog = { type: "install_output" as const, lines: ["Downloading Paper", "Done"] };
    act(() => {
      first.open();
      authenticate(first);
      first.receive({ type: "install_state", state: "running" });
      first.receive(backlog);
    });
    await waitFor(() => expect(terminal().text).toContain("Downloading Paper"));
    const sockets = FakeWebSocket.instances.length;
    act(() => first.serverClose(1006));
    await waitFor(() => expect(FakeWebSocket.instances.length).toBe(sockets + 1), {
      timeout: 3000,
    });
    const second = FakeWebSocket.latest();
    act(() => {
      second.open();
      authenticate(second);
      second.receive({ type: "install_state", state: "running" });
      second.receive(backlog);
    });
    expect(occurrences(terminal().text, "Downloading Paper")).toBe(1);
    expect(occurrences(terminal().text, "Done")).toBe(1);
  });
});
