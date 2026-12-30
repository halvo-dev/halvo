import { act, screen, waitFor, within } from "@testing-library/react";
import { HttpResponse, http } from "msw";
import { describe, expect, it, vi } from "vitest";
import { TerminalView } from "@/features/console/terminal-view";
import { consoleSessionFrames, makeConsoleToken, makeServer, NODE_ORIGIN } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { FakeTerminal } from "@/test/fake-terminal";
import { FakeWebSocket } from "@/test/fake-websocket";
import { server } from "@/test/msw";

vi.mock(import("@/features/console/terminal-view"), async (load) => {
  const original = await load();
  return { ...original, TerminalView: vi.fn(original.TerminalView) };
});

const SERVER_ID = "srv_01jd0000000000000000000001";

async function openConsole(perms: "console.command"[] = ["console.command"]) {
  signIn();
  let tokens = 0;
  server.use(
    onGet("/api/client/servers/{server_id}", () => json(makeServer({ runtime_state: "running" }))),
    onPost("/api/client/servers/{server_id}/console-token", ({ params }) => {
      expect(params.server_id).toBe(SERVER_ID);
      tokens += 1;
      return json(makeConsoleToken({ token: `EXAMPLE.console.token.${tokens}` }));
    }),
  );
  const app = renderApp(`/servers/${SERVER_ID}`);
  await screen.findByRole("heading", { name: "Console" });
  await waitFor(() => expect(FakeWebSocket.instances.length).toBeGreaterThan(0));
  const ws = FakeWebSocket.latest();
  act(() => {
    ws.open();
    // Relative to the real clock the socket uses: a fixed date would schedule
    // the token refresh at once once that date is past.
    ws.receive({
      type: "auth_ok",
      expires_at: new Date(Date.now() + 10 * 60_000).toISOString(),
      perms,
    });
  });
  return { ...app, ws, tokenCount: () => tokens };
}

function terminal(): FakeTerminal {
  const instance = FakeTerminal.instances.find((candidate) => !candidate.disposed);
  if (instance === undefined) throw new Error("No open terminal");
  return instance;
}

describe("ConsolePanel (AC-46, AC-47)", () => {
  it("updates 1.8 of 2 GiB and the CPU profile without rendering the terminal", async () => {
    const { ws } = await openConsole();
    const before = vi.mocked(TerminalView).mock.calls.length;
    expect(before).toBeGreaterThan(0);
    const at = Date.now();
    const gibibyte = 1024 ** 3;
    act(() => {
      for (const [offset, cpu] of [
        [0, 40],
        [10_000, 55],
      ] as const) {
        ws.receive({
          type: "stats",
          sampled_at: new Date(at + offset).toISOString(),
          cpu_usage_permille: cpu,
          memory_current_bytes: Math.round(1.8 * gibibyte),
          memory_max_bytes: 2 * gibibyte,
          disk_used_bytes: 50_000_000,
          disk_state: "ok",
          network_rx_bytes: offset,
          network_tx_bytes: offset * 2,
        });
      }
    });
    expect(screen.getByRole("meter", { name: "Memory" })).toHaveAttribute(
      "aria-valuetext",
      "1.8 GiB / 2 GiB, near the limit",
    );
    expect(document.querySelector("[data-cpu-profile]")).toHaveAttribute(
      "data-cpu-profile",
      "ridge",
    );
    expect(vi.mocked(TerminalView).mock.calls).toHaveLength(before);
  });

  // AC: SPEC-0001 AC-47
  it("reaches the command input by Tab, sends with Enter and retains keyboard focus", async () => {
    const { ws, user } = await openConsole();
    const input = screen.getByRole("textbox", { name: "Console command" });
    // Start at the document, then traverse the real controls; a missing
    // tab stop must fail rather than being hidden by click/type focusing.
    for (let tabs = 0; tabs < 80 && document.activeElement !== input; tabs += 1) {
      await user.tab();
    }
    expect(input).toHaveFocus();
    await user.keyboard("hello{Enter}");
    expect(ws.sentMessages.at(-1)).toEqual({ type: "command", line: "hello" });
    expect(input).toHaveValue("");
    expect(input).toHaveFocus();
    await user.keyboard("{ArrowUp}");
    expect(input).toHaveValue("hello");
    await user.tab();
    expect(input).not.toHaveFocus();
  });

  // Alpenglow, rule 5: the view controls never take the place in the command field.
  it("keeps the command field focused after filter, follow and reconnect", async () => {
    const { ws, user } = await openConsole();
    const input = screen.getByRole("textbox", { name: "Console command" });
    await user.click(input);
    await user.click(screen.getByRole("button", { name: "Errors" }));
    expect(screen.getByRole("button", { name: "Errors" })).toHaveAttribute("aria-pressed", "true");
    expect(input).toHaveFocus();
    await user.click(screen.getByRole("button", { name: "Follow" }));
    expect(screen.getByRole("button", { name: "Follow" })).toHaveAttribute("aria-pressed", "false");
    expect(input).toHaveFocus();

    act(() => ws.serverClose(1006));
    await waitFor(() => expect(input).toBeDisabled());
    // A browser drops the focus of a field that becomes disabled; jsdom does not.
    act(() => input.blur());
    expect(document.body).toHaveFocus();
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(2), { timeout: 3000 });
    const next = FakeWebSocket.latest();
    act(() => {
      next.open();
      next.receive({
        type: "auth_ok",
        expires_at: new Date(Date.now() + 10 * 60_000).toISOString(),
        perms: ["console.command"],
      });
      next.receive({ type: "status", state: "running" });
    });
    await waitFor(() => expect(input).toBeEnabled());
    expect(input).toHaveFocus();
  });

  it("says once that the filter hides every line, until a matching line arrives", async () => {
    const { ws, user } = await openConsole();
    const note = () => document.querySelector("[data-console-empty-filter]");
    const input = screen.getByRole("textbox", { name: "Console command" });
    // The live region is there before the text, so the text is announced.
    expect(note()).toHaveAttribute("aria-live", "polite");
    expect(note()).toBeEmptyDOMElement();
    act(() => ws.receive({ type: "output", lines: ["[12:00:00 INFO]: Done"] }));
    expect(note()).toBeEmptyDOMElement();

    await user.click(input);
    await user.click(screen.getByRole("button", { name: "Errors" }));
    expect(note()).toHaveTextContent("No errors in the loaded output.");
    expect(input).toHaveFocus();
    const region = note();
    const text = region?.firstChild;
    // More hidden lines leave the text alone: it is not announced again.
    act(() => ws.receive({ type: "output", lines: ["[12:00:01 WARN]: Can't keep up!"] }));
    expect(note()).toBe(region);
    expect(note()?.firstChild).toBe(text);

    await user.click(screen.getByRole("button", { name: "Warnings" }));
    expect(note()).toBeEmptyDOMElement();
    await user.click(screen.getByRole("button", { name: "Errors" }));
    expect(note()).toHaveTextContent("No errors in the loaded output.");
    act(() => ws.receive({ type: "output", lines: ["[12:00:02 ERROR]: Broken"] }));
    expect(note()).toBeEmptyDOMElement();
    expect(screen.queryByRole("button", { name: "Show all lines" })).toBeNull();
    expect(terminal().text).toContain("Broken");
    expect(input).toHaveFocus();
  });

  it("leads back to all lines from the empty filter result and keeps the focus in the console", async () => {
    const { ws, user } = await openConsole();
    act(() => ws.receive({ type: "output", lines: ["[12:00:00 INFO]: Done"] }));
    await user.click(screen.getByRole("button", { name: "Warnings" }));
    expect(terminal().text).not.toContain("Done");
    const back = screen.getByRole("button", { name: "Show all lines" });
    act(() => back.focus());
    await user.keyboard("{Enter}");
    expect(terminal().text).toContain("Done");
    expect(screen.getByRole("button", { name: "All" })).toHaveAttribute("aria-pressed", "true");
    expect(screen.queryByRole("button", { name: "Show all lines" })).toBeNull();
    expect(screen.getByRole("region", { name: "Console output" })).toHaveFocus();

    // The same when a matching line takes the button away.
    await user.click(screen.getByRole("button", { name: "Warnings" }));
    act(() => screen.getByRole("button", { name: "Show all lines" }).focus());
    act(() => ws.receive({ type: "output", lines: ["[12:00:01 WARN]: Can't keep up!"] }));
    expect(screen.getByRole("region", { name: "Console output" })).toHaveFocus();
  });

  it("shows no empty text without output and does not repeat it after a reconnect", async () => {
    const { ws, user } = await openConsole();
    const note = () => document.querySelector("[data-console-empty-filter]");
    await user.click(screen.getByRole("button", { name: "Errors" }));
    expect(note()).toBeEmptyDOMElement();
    act(() => ws.receive({ type: "output", lines: ["[12:00:00 INFO]: Done"] }));
    const text = note()?.firstChild;
    expect(note()).toHaveTextContent("No errors in the loaded output.");
    act(() => ws.serverClose(1006));
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(2), { timeout: 3000 });
    const next = FakeWebSocket.latest();
    act(() => {
      next.open();
      next.receive({
        type: "auth_ok",
        expires_at: new Date(Date.now() + 10 * 60_000).toISOString(),
        perms: ["console.command"],
      });
    });
    expect(note()?.firstChild).toBe(text);
    act(() => next.receive({ type: "output", lines: ["[12:00:00 INFO]: Done"] }));
    expect(note()?.firstChild).toBe(text);
  });

  it("does not pull the focus back when the person went elsewhere meanwhile", async () => {
    const { ws, user } = await openConsole();
    const input = screen.getByRole("textbox", { name: "Console command" });
    await user.click(input);
    act(() => ws.serverClose(1006));
    await waitFor(() => expect(input).toBeDisabled());
    const back = screen.getByRole("link", { name: "Back to servers" });
    act(() => back.focus());
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(2), { timeout: 3000 });
    const next = FakeWebSocket.latest();
    act(() => {
      next.open();
      next.receive({
        type: "auth_ok",
        expires_at: new Date(Date.now() + 10 * 60_000).toISOString(),
        perms: ["console.command"],
      });
      next.receive({ type: "status", state: "running" });
    });
    await waitFor(() => expect(input).toBeEnabled());
    expect(back).toHaveFocus();
  });

  // AC: SPEC-0001 AC-47 (TASK-0480): the output region is a tab stop right
  // before the command field; xterm's helper textarea is not (TASK-0433 AC-05).
  it("reaches the console output by Tab, scrolls it by key and tabs on to the command field", async () => {
    const { user } = await openConsole();
    const output = screen.getByRole("region", { name: "Console output" });
    const input = screen.getByRole("textbox", { name: "Console command" });
    const reached: Element[] = [];
    for (let tabs = 0; tabs < 80 && document.activeElement !== input; tabs += 1) {
      await user.tab();
      if (document.activeElement !== null) reached.push(document.activeElement);
    }
    expect(input).toHaveFocus();
    expect(reached.at(-2)).toBe(output);
    expect(reached.some((element) => element.tagName === "TEXTAREA")).toBe(false);
    await user.tab({ shift: true });
    expect(output).toHaveFocus();
    await user.keyboard("{PageUp}{ArrowUp}{ArrowDown}{PageDown}{Home}{End}");
    expect(terminal().scrolls).toEqual([
      "pages:-1",
      "lines:-1",
      "lines:1",
      "pages:1",
      "top",
      "bottom",
    ]);
  });

  // AC: SPEC-0001 AC-46
  it("shows session_revoked once, does not reconnect, and gets one new token on Reconnect (SPEC-0003 S-03)", async () => {
    const { ws, user, tokenCount } = await openConsole();
    act(() => {
      ws.receive({ type: "error", code: "session_revoked", message: "session revoked" });
      ws.serverClose(4401);
    });
    const log = screen.getByRole("log", { name: "Console messages" });
    expect(
      await within(log).findAllByText(/Your session was ended, for example by a password change\./),
    ).toHaveLength(1);
    expect(await screen.findByText("Disconnected.")).toBeInTheDocument();
    const sockets = FakeWebSocket.instances.length;
    await act(() => new Promise((resolve) => setTimeout(resolve, 1_200)));
    expect(FakeWebSocket.instances.length).toBe(sockets);
    expect(tokenCount()).toBe(1);
    expect(within(log).getAllByText(/Your session was ended/)).toHaveLength(1);
    await user.click(screen.getByRole("button", { name: "Reconnect" }));
    await waitFor(() => expect(tokenCount()).toBe(2));
  });

  // AC: SPEC-0001 AC-46
  it("uses a read-only xterm and renders status, output, notice and error frames", async () => {
    const { ws } = await openConsole();
    // Read-only, and with xterm's accessibility tree (S1).
    expect(terminal().options).toMatchObject({ disableStdin: true, screenReaderMode: true });

    act(() => {
      for (const frame of consoleSessionFrames.slice(1)) ws.receive(frame);
    });

    expect(await screen.findByText("Connected")).toBeInTheDocument();
    expect(terminal().text).toBe("Halvo test server ready\r\necho: earlier line\r\n");
    const log = screen.getByRole("log", { name: "Console messages" });
    expect(within(log).getByText(/42 lines of output were dropped/)).toBeInTheDocument();
    expect(within(log).getByText(/The server is not running\./)).toBeInTheDocument();
  });

  it("sums a repeated notice in one line instead of squeezing the output", async () => {
    const { ws } = await openConsole();
    act(() => {
      ws.receive({ type: "notice", code: "output_throttled", count: 100 });
      ws.receive({ type: "notice", code: "output_throttled", count: 20 });
      ws.receive({ type: "notice", code: "output_dropped", count: 3 });
      ws.receive({ type: "notice", code: "output_throttled", count: 5 });
    });
    const log = screen.getByRole("log", { name: "Console messages" });
    expect(
      within(log)
        .getAllByRole("listitem")
        .map((item) => item.textContent),
    ).toEqual([
      expect.stringMatching(/^120 lines of output were held back/),
      expect.stringMatching(/^3 lines of output were dropped/),
      expect.stringMatching(/^5 lines of output were held back/),
    ]);
  });

  // AC: SPEC-0001 AC-46
  it("writes output to the terminal only, never as HTML", async () => {
    const { ws } = await openConsole();
    const hostile = '<img src=x onerror="window.__pwned=1"><b>bold</b>';
    act(() => ws.receive({ type: "output", lines: [hostile] }));
    expect(terminal().text).toContain(hostile);
    // The whole page, not only the output: the header's picture is the one image.
    expect(document.querySelector("img:not([data-slot=server-thumb])")).toBeNull();
    expect(document.querySelector("[onerror]")).toBeNull();
    expect(document.querySelector("b")).toBeNull();
  });

  // AC: SPEC-0001 AC-46
  it("maps 24-bit colours to the palette before writing (no inline styles under the CSP)", async () => {
    const { ws } = await openConsole();
    const esc = String.fromCharCode(27);
    act(() => ws.receive({ type: "output", lines: [`${esc}[38;2;255;0;0mred${esc}[0m`] }));
    expect(terminal().text).toBe(`${esc}[38;5;196mred${esc}[0m\r\n`);
  });

  // AC: SPEC-0001 AC-46
  it("shows exactly one notice when the token expires and offers to reconnect", async () => {
    const { ws, user } = await openConsole();
    act(() => {
      ws.receive({ type: "error", code: "token_expired", message: "token expired" });
      ws.serverClose(4401);
    });

    const log = screen.getByRole("log", { name: "Console messages" });
    expect(within(log).getAllByText(/session expired/)).toHaveLength(1);
    expect(screen.getAllByText(/session expired/)).toHaveLength(1);
    expect(screen.getByText("Disconnected.")).toBeInTheDocument();
    expect(FakeWebSocket.instances).toHaveLength(1);

    await user.click(screen.getByRole("button", { name: "Reconnect" }));
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(2));
  });

  // AC: SPEC-0001 AC-46
  it("sends commands and keeps a history for ↑/↓", async () => {
    const { ws, user } = await openConsole();
    const input = screen.getByLabelText("Console command");

    await user.type(input, "say one{Enter}");
    await user.type(input, "say two{Enter}");
    expect(ws.sentMessages.slice(1)).toEqual([
      { type: "command", line: "say one" },
      { type: "command", line: "say two" },
    ]);
    expect(input).toHaveValue("");

    await user.type(input, "draft");
    await user.keyboard("{ArrowUp}");
    expect(input).toHaveValue("say two");
    await user.keyboard("{ArrowUp}");
    expect(input).toHaveValue("say one");
    await user.keyboard("{ArrowUp}");
    expect(input).toHaveValue("say one");
    await user.keyboard("{ArrowDown}");
    expect(input).toHaveValue("say two");
    await user.keyboard("{ArrowDown}");
    expect(input).toHaveValue("draft");
  });

  // AC: SPEC-0001 AC-46
  it("rejects an over-long command with a clear error instead of sending it", async () => {
    const { ws, user } = await openConsole();
    const input = screen.getByLabelText("Console command");
    await user.click(input);
    await user.paste("x".repeat(2049));
    await user.keyboard("{Enter}");

    expect(screen.getByRole("alert")).toHaveTextContent(
      "The command is too long (at most 2,048 bytes).",
    );
    expect(input).toHaveAccessibleDescription(/too long/);
    expect(ws.sentMessages).toHaveLength(1);
  });

  // AC: SPEC-0001 AC-46
  it("disables the input without console.command in perms", async () => {
    await openConsole([]);
    expect(screen.getByLabelText("Console command")).toBeDisabled();
    expect(screen.getByLabelText("Console command")).toHaveAccessibleDescription(
      "You can read this console but not send commands.",
    );
    expect(screen.getByText("You can read this console but not send commands.")).toBeVisible();
  });

  // AC: SPEC-0001 AC-46
  it("reconnects after a network close with a fresh token", async () => {
    const { ws, tokenCount } = await openConsole();
    act(() => ws.serverClose(1006));
    expect(await screen.findByText(/Connection lost\. Reconnecting in 1 s/)).toBeInTheDocument();
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(2), { timeout: 3000 });
    expect(tokenCount()).toBe(2);
  });

  // AC: SPEC-0001 AC-46
  it("keeps the data-path token out of the query cache, storage, the URL and the DOM (S-13)", async () => {
    const { queryClient, router } = await openConsole();
    expect(serializedQueryCache(queryClient)).not.toContain("EXAMPLE.console.token");
    expect(JSON.stringify({ ...window.localStorage, ...window.sessionStorage })).not.toContain(
      "EXAMPLE.console.token",
    );
    expect(router.state.location.href).not.toContain("EXAMPLE");
    expect(document.body.innerHTML).not.toContain("EXAMPLE.console.token");
  });

  // AC: SPEC-0001 AC-46
  it("shows that the console cannot open while the node is offline", async () => {
    signIn();
    server.use(
      onGet("/api/client/servers/{server_id}", () => json(makeServer({ node_online: false }))),
      onPost("/api/client/servers/{server_id}/console-token", () => problem("node_offline")),
    );
    renderApp(`/servers/${SERVER_ID}`);
    expect(
      await screen.findByText(/The node is offline\. Trying again in 1 s/),
    ).toBeInTheDocument();
    expect(FakeWebSocket.instances).toHaveLength(0);
  });

  // TASK-0013: the first E2E run opened the console while the create command
  // was still on its way; the daemon closed with 4410 ("no longer on this
  // node"), which is final, so the console never connected once the server
  // was ready.
  // AC: SPEC-0001 AC-46
  it("opens no console connection until the server is set up on the node, then connects", async () => {
    signIn();
    let provisioning: "pending" | "ready" = "pending";
    let tokens = 0;
    server.use(
      onGet("/api/client/servers/{server_id}", () => json(makeServer({ provisioning }))),
      onPost("/api/client/servers/{server_id}/console-token", () => {
        tokens += 1;
        return json(makeConsoleToken());
      }),
    );
    const { queryClient } = renderApp(`/servers/${SERVER_ID}`);
    await screen.findByRole("heading", { name: "Console" });
    expect(
      await screen.findByText("The console is available once the server is set up on the node."),
    ).toBeInTheDocument();
    expect(FakeWebSocket.instances).toHaveLength(0);
    expect(tokens).toBe(0);

    provisioning = "ready";
    await act(() => queryClient.invalidateQueries());
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(1));
    expect(tokens).toBe(1);
    expect(
      screen.queryByText("The console is available once the server is set up on the node."),
    ).not.toBeInTheDocument();
  });

  // AC: SPEC-0001 AC-46
  it("opens no console connection when setting up the server failed", async () => {
    signIn();
    let tokens = 0;
    server.use(
      onGet("/api/client/servers/{server_id}", () =>
        json(makeServer({ provisioning: "failed", provisioning_error_type: null })),
      ),
      onPost("/api/client/servers/{server_id}/console-token", () => {
        tokens += 1;
        return json(makeConsoleToken());
      }),
    );
    renderApp(`/servers/${SERVER_ID}`);
    expect(
      await screen.findByText("The console is unavailable because setting up the server failed."),
    ).toBeInTheDocument();
    expect(FakeWebSocket.instances).toHaveLength(0);
    expect(tokens).toBe(0);
  });
});

describe("ConsolePanel with a self-signed node certificate (audit J-03)", () => {
  async function openUnreachableConsole(probe: "fails" | "answers") {
    signIn();
    let probes = 0;
    server.use(
      onGet("/api/client/servers/{server_id}", () =>
        json(makeServer({ runtime_state: "running" })),
      ),
      onPost("/api/client/servers/{server_id}/console-token", () => json(makeConsoleToken())),
      http.get(`${NODE_ORIGIN}/health/live`, () => {
        probes += 1;
        return probe === "fails" ? HttpResponse.error() : new HttpResponse(null, { status: 404 });
      }),
    );
    const app = renderApp(`/servers/${SERVER_ID}`);
    await screen.findByRole("heading", { name: "Console" });
    return { ...app, probes: () => probes };
  }

  async function failSocketsBeforeOpen(count: number) {
    for (let index = 0; index < count; index += 1) {
      await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(index + 1));
      act(() => FakeWebSocket.latest().serverClose(1006));
    }
  }

  it("explains how to trust the node, links to it and retries on request", async () => {
    const { user, probes } = await openUnreachableConsole("fails");
    await failSocketsBeforeOpen(2);

    const hint = await screen.findByText("Your browser does not trust this node yet");
    expect(hint).toBeInTheDocument();
    expect(probes()).toBe(1);
    expect(screen.getByText("Your browser cannot reach the node securely.")).toHaveAttribute(
      "data-connection",
      "closed",
    );
    const link = screen.getByRole("link", { name: "Open node-1.example.com:8443 in a new tab" });
    expect(link).toHaveAttribute("href", `${NODE_ORIGIN}`);
    expect(link).toHaveAttribute("target", "_blank");
    expect(link).toHaveAttribute("rel", "noopener noreferrer");
    expect(screen.queryByRole("button", { name: "Reconnect" })).not.toBeInTheDocument();

    // No endless silent loop: no timer is left (ws.test.ts proves it with fake timers).
    expect(FakeWebSocket.instances).toHaveLength(2);

    await user.click(screen.getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(3));
    // TASK-0760 AC-01: the hint waits with its button until the node was reached.
    expect(hint).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Trying again…" })).toHaveFocus();
    act(() => {
      FakeWebSocket.latest().open();
      FakeWebSocket.latest().receive({
        type: "auth_ok",
        expires_at: new Date(Date.now() + 10 * 60_000).toISOString(),
        perms: [],
      });
    });
    await waitFor(() =>
      expect(
        screen.queryByText("Your browser does not trust this node yet"),
      ).not.toBeInTheDocument(),
    );
    await waitFor(() => expect(screen.getByRole("heading", { name: "Console" })).toHaveFocus());
  });

  it("keeps the plain reconnect text when the node answers the probe", async () => {
    await openUnreachableConsole("answers");
    await failSocketsBeforeOpen(2);
    expect(await screen.findByText(/Connection lost\. Reconnecting in \d+ s…/)).toBeInTheDocument();
    expect(screen.queryByText("Your browser does not trust this node yet")).not.toBeInTheDocument();
  });
});
