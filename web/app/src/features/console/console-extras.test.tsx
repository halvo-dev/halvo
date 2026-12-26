// TASK-0586: the console extras in the real page: copy all and download
// (AC-01), the history across a reload (AC-02), carriage returns (AC-04) and
// a password prompt that keeps its entry out of the history.
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { CopyButton } from "@/components/ui/copy-button";
import { loadHistory, storeCommand } from "@/features/console/console-history";
import { makeConsoleToken, makeServer, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { FakeTerminal } from "@/test/fake-terminal";
import { FakeWebSocket } from "@/test/fake-websocket";
import { server } from "@/test/msw";
import { renderWithProviders } from "@/test/render";

const SERVER_ID = "srv_01jd0000000000000000000001";
const ESC = String.fromCharCode(27);

async function openConsole() {
  signIn(makeUser());
  server.use(
    onGet("/api/client/servers/{server_id}", () =>
      json(makeServer({ runtime_state: "running", name: "Survival Welt" })),
    ),
    onPost("/api/client/servers/{server_id}/console-token", () => json(makeConsoleToken())),
  );
  const app = renderApp(`/servers/${SERVER_ID}`);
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
    ws.receive({ type: "status", state: "running" });
  });
  return { ...app, ws };
}

function terminal(): FakeTerminal {
  const instance = FakeTerminal.instances.find((candidate) => !candidate.disposed);
  if (instance === undefined) throw new Error("No open terminal");
  return instance;
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("console extras (Task: TASK-0586)", () => {
  it("AC-01: copy all and download give the shown output as plain text, the file named by server and time", async () => {
    const { ws, user } = await openConsole();
    // No output yet: nothing to copy or download.
    expect(screen.queryByRole("button", { name: "Copy all" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Download" })).toBeNull();
    act(() =>
      ws.receive({
        type: "output",
        lines: [
          `${ESC}[32m[12:00:00 INFO]: Done (3.2s)!${ESC}[0m`,
          `${ESC}[33m[12:00:01 WARN]: Can't keep up!${ESC}[0m`,
          "Loading 10%\rLoading 100%",
        ],
      }),
    );
    await user.click(await screen.findByRole("button", { name: "Copy all" }));
    expect(await navigator.clipboard.readText()).toBe(
      "[12:00:00 INFO]: Done (3.2s)!\n[12:00:01 WARN]: Can't keep up!\nLoading 100%\n",
    );
    expect(await screen.findByText("Copied")).toBeInTheDocument();

    // The level filter narrows what is shown, and so what is copied.
    await user.click(screen.getByRole("button", { name: "Warnings" }));
    await user.click(screen.getByRole("button", { name: "Copy all" }));
    expect(await navigator.clipboard.readText()).toBe("[12:00:01 WARN]: Can't keep up!\n");

    const blobs: Blob[] = [];
    vi.spyOn(URL, "createObjectURL").mockImplementation((blob) => {
      blobs.push(blob as Blob);
      return "blob:console-log";
    });
    vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    const downloads: string[] = [];
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
      this: HTMLAnchorElement,
    ) {
      downloads.push(this.download);
    });
    await user.click(screen.getByRole("button", { name: "All" }));
    await user.click(screen.getByRole("button", { name: "Download" }));
    expect(downloads).toHaveLength(1);
    expect(downloads[0]).toMatch(/^survival-welt-console-\d{4}-\d{2}-\d{2}-\d{6}\.log$/);
    const text = await blobs[0]?.text();
    expect(text).toBe(
      "[12:00:00 INFO]: Done (3.2s)!\n[12:00:01 WARN]: Can't keep up!\nLoading 100%\n",
    );
    expect(text).not.toContain(ESC);
    expect(blobs[0]?.type).toBe("text/plain;charset=utf-8");
  });

  it("AC-01 in a narrow console: the command row's menu copies and downloads the same text", async () => {
    const { ws, user } = await openConsole();
    expect(screen.queryByRole("button", { name: "More console actions" })).toBeNull();
    act(() =>
      ws.receive({
        type: "output",
        lines: [`${ESC}[32m[12:00:00 INFO]: Done (3.2s)!${ESC}[0m`, "Loading 10%\rLoading 100%"],
      }),
    );
    const more = await screen.findByRole("button", { name: "More console actions" });
    await user.click(more);
    await user.click(await screen.findByRole("menuitem", { name: "Copy all" }));
    expect(await navigator.clipboard.readText()).toBe(
      "[12:00:00 INFO]: Done (3.2s)!\nLoading 100%\n",
    );
    // The menu is closed, so the status line sits beside its button.
    expect(await screen.findByText("Copied")).toBeInTheDocument();
    expect(screen.queryByRole("menu")).toBeNull();

    const blobs: Blob[] = [];
    vi.spyOn(URL, "createObjectURL").mockImplementation((blob) => {
      blobs.push(blob as Blob);
      return "blob:console-log";
    });
    vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    const downloads: string[] = [];
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
      this: HTMLAnchorElement,
    ) {
      downloads.push(this.download);
    });
    await user.click(more);
    await user.click(await screen.findByRole("menuitem", { name: "Download" }));
    expect(downloads[0]).toMatch(/^survival-welt-console-\d{4}-\d{2}-\d{2}-\d{6}\.log$/);
    expect(await blobs[0]?.text()).toBe("[12:00:00 INFO]: Done (3.2s)!\nLoading 100%\n");
  });

  it("AC-02: the command history survives a reload of the page", async () => {
    const first = await openConsole();
    await first.user.type(screen.getByRole("textbox", { name: "Console command" }), "list{Enter}");
    await first.user.type(
      screen.getByRole("textbox", { name: "Console command" }),
      "say hi{Enter}",
    );
    first.unmount();

    const second = await openConsole();
    const input = screen.getByRole("textbox", { name: "Console command" });
    await second.user.click(input);
    await second.user.keyboard("{ArrowUp}");
    expect(input).toHaveValue("say hi");
    await second.user.keyboard("{ArrowUp}");
    expect(input).toHaveValue("list");
  });

  it("AC-04: a carriage return overwrites the line in the terminal (progress bar)", async () => {
    const { ws } = await openConsole();
    act(() =>
      ws.receive({
        type: "output",
        lines: [
          "Preparing spawn area: 0%\rPreparing spawn area: 57%\rPreparing spawn area: 100%",
          "[12:00:05 INFO]: Done",
        ],
      }),
    );
    expect(terminal().text).toBe("Preparing spawn area: 100%\r\n[12:00:05 INFO]: Done\r\n");
  });

  it("negative 2: an entry typed at a password prompt is masked and never stored", async () => {
    const { ws, user } = await openConsole();
    act(() => ws.receive({ type: "output", lines: ["Enter password for admin:"] }));
    const field = await screen.findByLabelText("Console command");
    expect(field).toHaveAttribute("type", "password");
    expect(field).toHaveAccessibleDescription(
      /The server asks for a password\. Your entry is hidden and is not kept in the command history\./,
    );
    await user.type(field, "hunter2{Enter}");
    expect(ws.sentMessages.at(-1)).toEqual({ type: "command", line: "hunter2" });
    expect(JSON.stringify({ ...window.localStorage })).not.toContain("hunter2");

    // The next line is no prompt: a normal field again, and its commands are kept.
    act(() => ws.receive({ type: "output", lines: ["[12:00:06 INFO]: Logged in"] }));
    const input = await screen.findByRole("textbox", { name: "Console command" });
    await user.type(input, "list{Enter}");
    await user.keyboard("{ArrowUp}");
    expect(input).toHaveValue("list");
    await user.keyboard("{ArrowUp}");
    expect(input).toHaveValue("list");
    expect(JSON.stringify({ ...window.localStorage })).toContain("list");
  });

  it.each([
    ["a successful logout", () => new Response(null, { status: 204 })],
    ["a 401 on logout (already signed out)", () => problem("unauthorized")],
  ])("AC-02: signing out removes the stored history (%s)", async (_, answer) => {
    const user = signIn(makeUser());
    storeCommand(user.id, SERVER_ID, "whitelist add alex");
    server.use(
      onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
      onPost("/api/client/auth/logout", answer),
    );
    const app = renderApp("/servers");
    await app.user.click(await screen.findByRole("button", { name: /^User menu/ }));
    await app.user.click(await screen.findByRole("menuitem", { name: "Sign out" }));
    await screen.findByRole("heading", { level: 1, name: "Sign in to Halvo" });
    expect(loadHistory(user.id, SERVER_ID)).toEqual([]);
    expect(JSON.stringify({ ...window.localStorage })).not.toContain("whitelist add alex");
  });

  it("AC-02: a failed sign-out keeps the history (the session may still be valid)", async () => {
    const user = signIn(makeUser());
    storeCommand(user.id, SERVER_ID, "list");
    server.use(
      onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
      onPost("/api/client/auth/logout", () => problem("internal")),
    );
    const app = renderApp("/servers");
    await app.user.click(await screen.findByRole("button", { name: /^User menu/ }));
    await app.user.click(await screen.findByRole("menuitem", { name: "Sign out" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Sign-out failed");
    expect(loadHistory(user.id, SERVER_ID)).toEqual(["list"]);
  });
});

describe("CopyButton with a lazy value (Task: TASK-0586 AC-01)", () => {
  it("reads the value only when clicked", async () => {
    const value = vi.fn(() => "the whole output\n");
    const user = userEvent.setup();
    renderWithProviders(<CopyButton value={value}>Copy all</CopyButton>);
    expect(value).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "Copy all" }));
    expect(value).toHaveBeenCalledTimes(1);
    expect(await navigator.clipboard.readText()).toBe("the whole output\n");
  });
});
