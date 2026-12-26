import type { ServerStatusState } from "@halvo/ws-types";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { describe, expect, it, vi } from "vitest";
import { useServerConsole } from "@/features/console/console-panel";
import {
  RESOURCE_REFRESH_MS,
  STATUS_REFRESH_BURST_MS,
  serverKeys,
} from "@/features/servers/server-queries";
import type { Server } from "@/lib/api";
import {
  makeConsoleToken,
  makeLastCommand,
  makeResourceServer,
  makeServer,
} from "@/mocks/fixtures";
import { json, onGet, onPost } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { FakeWebSocket } from "@/test/fake-websocket";
import { server } from "@/test/msw";

const SERVER_A = "srv_01jd0000000000000000000001";
const SERVER_B = "srv_01jd0000000000000000000002";
/** The end of a burst, with a margin. */
const BURST_END_MS = (STATUS_REFRESH_BURST_MS.at(-1) ?? 0) + 1_000;

type LastExit = NonNullable<Server["last_exit"]>;
type LastCrash = NonNullable<Server["last_crash"]>;

const iso = (ms: number) => new Date(ms).toISOString();
const exitAt = (reason: string, ms: number, code: number | null = 137): LastExit => ({
  reason: reason as LastExit["reason"],
  exit_code: code,
  occurred_at: iso(ms),
});
const crashAt = (ms: number, decision: LastCrash["decision"] = "policy_disabled"): LastCrash => ({
  at: iso(ms),
  exit_code: 137,
  oom: true,
  decision,
});

/**
 * The panel's rows: every GET returns what the panel has stored for that
 * server at that moment; `store` is the panel committing a node event or
 * report.
 */
function servePanel(initial: Server, others: Server[] = []) {
  const rows = new Map<string, Server>([initial, ...others].map((row) => [row.id, row]));
  const reads = new Map<string, number>();
  server.use(
    onGet("/api/client/servers/{server_id}", ({ params }) => {
      const id = String(params.server_id);
      reads.set(id, (reads.get(id) ?? 0) + 1);
      return json(rows.get(id) ?? initial);
    }),
    onPost("/api/client/servers/{server_id}/console-token", () =>
      json(makeConsoleToken({ expires_at: new Date(Date.now() + 10 * 60_000).toISOString() })),
    ),
  );
  return {
    store: (next: Partial<Server>, id: string = initial.id) => {
      const row = rows.get(id) ?? initial;
      rows.set(id, { ...row, ...next });
    },
    reads: (id: string = initial.id) => reads.get(id) ?? 0,
  };
}

/**
 * Fakes the timers and the clock; they still advance with real time, so
 * Testing Library's waits and the mock network keep working.
 */
function fakeTimers() {
  vi.useFakeTimers({
    toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date"],
    shouldAdvanceTime: true,
  });
}

const advance = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));

/** Connects the newest console socket and reports `state`. */
async function connectConsole(state: ServerStatusState, count: number) {
  await waitFor(() => expect(FakeWebSocket.instances.length).toBe(count));
  const ws = FakeWebSocket.latest();
  act(() => {
    ws.open();
    ws.receive({
      type: "auth_ok",
      expires_at: new Date(Date.now() + 10 * 60_000).toISOString(),
      perms: ["console.command"],
    });
    ws.receive({ type: "status", state });
  });
  return ws;
}

/** Opens the server page with its console connected and reporting `state`. */
async function openPage(state: ServerStatusState, id = SERVER_A) {
  const app = renderApp(`/servers/${id}`);
  await screen.findByRole("heading", { name: "Console" });
  const ws = await connectConsole(state, 1);
  return { ...app, ws };
}

const lastExit = (reason: string) => document.querySelector(`[data-last-exit="${reason}"]`);

/** Advances until `done` holds or the burst is over. */
async function burstUntil(done: () => boolean) {
  let elapsed = 0;
  while (!done() && elapsed < BURST_END_MS) {
    await advance(500);
    elapsed += 500;
  }
}

/** Lets the reads a frame causes at once (the crash card's reload) finish, before the burst's first read. */
async function settleImmediateReads() {
  await advance((STATUS_REFRESH_BURST_MS[0] ?? 1_500) - 200);
}

describe("useServerConsole onStatus (TASK-0473)", () => {
  it("sees every frame of an offline, starting, running sequence React renders as one", async () => {
    signIn();
    servePanel(makeServer({ runtime_state: "running" }));
    const seen: ServerStatusState[] = [];
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    );
    const { result } = renderHook(
      () => useServerConsole(SERVER_A, { onStatus: (state) => seen.push(state) }),
      { wrapper },
    );
    await connectConsole("running", 1);
    act(() => {
      const ws = FakeWebSocket.latest();
      ws.receive({ type: "status", state: "offline" });
      ws.receive({ type: "status", state: "starting" });
      ws.receive({ type: "status", state: "running" });
    });
    expect(seen).toEqual(["running", "offline", "starting", "running"]);
    // React state only shows where the batch ended.
    expect(result.current.state).toBe("running");
  });
});

describe("server page rereads the server after the console's state changes (TASK-0473)", () => {
  // Task: TASK-0473 AC-02. The CI failure of SPEC-0004 AC-41 (HAR): the OOM
  // exit at 18:33:02.768, the page's reload at 18:33:02.772 still read
  // runtime_state "running" with the deliberate stop as last exit, and the
  // next read came with the 30 s resource refresh. An offline row (the page's
  // own old read, or a Hello snapshot that sets the state before the exit
  // arrives) can carry the previous exit too.
  it.each([
    ["the crash card's reload reads the old running row", "running", false],
    ["the page's row already says offline", "offline", false],
    ["a Hello snapshot sets offline before the exit arrives", "running", true],
  ] as const)(
    "shows an OOM exit the panel stores after the console's offline frame: %s",
    async (_name, initial, snapshot) => {
      fakeTimers();
      signIn();
      const start = makeLastCommand({
        action: "start",
        status: "succeeded",
        completed_at: new Date(Date.now() - 1_000).toISOString(),
      });
      const panel = servePanel(
        makeServer({
          runtime_state: initial,
          last_command: start,
          last_exit: exitAt("stopped", Date.now() - 2_000, 0),
          last_crash: null,
        }),
      );
      const { ws } = await openPage("running");
      await vi.waitFor(() => expect(panel.reads()).toBeGreaterThan(0));

      // The daemon sends the frame as it journals the event the panel stores later.
      act(() => ws.receive({ type: "status", state: "offline" }));
      if (snapshot) {
        panel.store({ runtime_state: "offline" });
        await advance(2_000);
      }
      const at = Date.now();
      panel.store({
        runtime_state: "offline",
        last_exit: exitAt("out_of_memory", at),
        last_crash: crashAt(at),
      });

      // Well before the 30 s resource refresh.
      await burstUntil(() => lastExit("out_of_memory") !== null);
      expect(lastExit("out_of_memory")).not.toBeNull();
      expect(document.querySelectorAll("[data-last-exit]")).toHaveLength(1);
      expect(lastExit("stopped")).toBeNull();
    },
  );

  // Review: the panel stores the exit with the offline state and the crash
  // report (ServerRuntimeReport) separately, later.
  it("picks up a crash report the panel stores seconds after the exit", async () => {
    fakeTimers();
    signIn();
    const panel = servePanel(
      makeServer({
        runtime_state: "running",
        last_exit: exitAt("stopped", Date.now() - 2_000, 0),
        last_crash: null,
      }),
    );
    const { ws, queryClient } = await openPage("running");
    await vi.waitFor(() => expect(panel.reads()).toBeGreaterThan(0));
    const cached = () => queryClient.getQueryData<Server>(serverKeys.detail(SERVER_A));

    act(() => ws.receive({ type: "status", state: "offline" }));
    const at = Date.now();
    panel.store({ runtime_state: "offline", last_exit: exitAt("out_of_memory", at) });
    await burstUntil(() => cached()?.last_exit?.reason === "out_of_memory");
    expect(cached()?.last_crash ?? null).toBeNull();

    await advance(4_000);
    panel.store({ last_crash: crashAt(at + 2) });
    await burstUntil(() => cached()?.last_crash != null);
    expect(cached()?.last_crash?.decision).toBe("policy_disabled");
  });

  // Review: a browser clock 120 s ahead of the node; the rereads read no
  // clock. (The crash card's own text still matches the exit to its time
  // with the browser clock, console-panel.tsx CrashSummary, a separate rule.)
  it("does the same with the browser's clock two minutes ahead", async () => {
    fakeTimers();
    signIn();
    const panel = servePanel(
      makeServer({
        runtime_state: "running",
        last_exit: exitAt("stopped", Date.now() - 2_000, 0),
        last_crash: null,
      }),
    );
    const { ws, queryClient } = await openPage("running");
    await vi.waitFor(() => expect(panel.reads()).toBeGreaterThan(0));
    const cached = () => queryClient.getQueryData<Server>(serverKeys.detail(SERVER_A));
    const nodeNow = Date.now();
    vi.setSystemTime(nodeNow + 120_000);

    act(() => ws.receive({ type: "status", state: "offline" }));
    panel.store({
      runtime_state: "offline",
      last_exit: exitAt("out_of_memory", nodeNow),
      last_crash: crashAt(nodeNow),
    });
    await burstUntil(() => cached()?.last_crash != null);
    expect(cached()?.last_exit?.reason).toBe("out_of_memory");
    expect(cached()?.last_crash?.decision).toBe("policy_disabled");
  });

  // Review: two exits in a row; a read between them returns the first exit and
  // its report, the second pair arrives later.
  it("follows a second exit when a read between them returns the first exit and its report", async () => {
    fakeTimers();
    signIn();
    const panel = servePanel(
      makeServer({
        runtime_state: "running",
        last_exit: exitAt("stopped", Date.now() - 60_000, 0),
        last_crash: null,
      }),
    );
    const { ws, queryClient } = await openPage("running");
    await vi.waitFor(() => expect(panel.reads()).toBeGreaterThan(0));
    const cached = () => queryClient.getQueryData<Server>(serverKeys.detail(SERVER_A));

    // Both crashes reach the console before the page reads either one's facts.
    const first = Date.now();
    act(() => ws.receive({ type: "status", state: "offline" }));
    act(() => ws.receive({ type: "status", state: "starting" }));
    act(() => ws.receive({ type: "status", state: "running" }));
    const second = first + 400;
    act(() => ws.receive({ type: "status", state: "offline" }));
    // The panel has stored only the first crash so far (its offline state and
    // report, not yet the restart): state and facts look settled.
    panel.store({
      runtime_state: "offline",
      last_exit: exitAt("out_of_memory", first),
      last_crash: crashAt(first, "restarted"),
    });
    await burstUntil(() => cached()?.last_crash?.decision === "restarted");
    expect(cached()?.last_exit?.occurred_at).toBe(iso(first));

    await advance(2_000);
    panel.store({
      runtime_state: "offline",
      crash_locked: true,
      last_exit: exitAt("out_of_memory", second),
      last_crash: crashAt(second, "crash_locked"),
    });
    await burstUntil(() => cached()?.last_crash?.decision === "crash_locked");
    expect(cached()?.last_exit?.occurred_at).toBe(iso(second));
    expect(cached()?.crash_locked).toBe(true);
  });

  // Review: a crash and its automatic restart rendered as one React batch.
  it("rereads after an offline, starting, running sequence that renders as one", async () => {
    fakeTimers();
    signIn();
    const panel = servePanel(
      makeServer({
        runtime_state: "running",
        last_exit: exitAt("stopped", Date.now() - 60_000, 0),
        last_crash: null,
      }),
    );
    const { ws } = await openPage("running");
    await vi.waitFor(() => expect(panel.reads()).toBeGreaterThan(0));

    act(() => {
      ws.receive({ type: "status", state: "offline" });
      ws.receive({ type: "status", state: "starting" });
      ws.receive({ type: "status", state: "running" });
    });
    const at = Date.now();
    panel.store({
      runtime_state: "running",
      last_exit: exitAt("out_of_memory", at),
      last_crash: crashAt(at, "restarted"),
    });
    await burstUntil(() => lastExit("out_of_memory") !== null);
    expect(lastExit("out_of_memory")).not.toBeNull();
    expect(lastExit("out_of_memory")).toHaveTextContent(
      /out of memory.*Exit code 137.*Automatic restart scheduled/,
    );
  });

  it("follows a start from elsewhere that the page's offline read does not poll for", async () => {
    fakeTimers();
    signIn();
    const panel = servePanel(makeServer({ runtime_state: "offline", last_exit: null }));
    const { ws } = await openPage("offline");
    expect(await screen.findByRole("button", { name: "Start the server" })).toBeInTheDocument();

    // Another tab (or the API) starts the server: only the console sees it.
    act(() => ws.receive({ type: "status", state: "starting" }));
    act(() => ws.receive({ type: "status", state: "running" }));
    panel.store({ runtime_state: "running" });
    await burstUntil(() => screen.queryByRole("button", { name: "Start the server" }) === null);
    expect(screen.queryByRole("button", { name: "Start the server" })).toBeNull();
  });

  it("rereads at 1.5, 3, 6, 12 and 24 s, then only at the normal pace", async () => {
    fakeTimers();
    signIn();
    const panel = servePanel(makeServer({ runtime_state: "offline", last_exit: null }));
    const { ws } = await openPage("offline");
    await screen.findByRole("button", { name: "Start the server" });
    act(() => ws.receive({ type: "status", state: "starting" }));
    // The panel never catches up: the burst ends anyway.
    const before = panel.reads();
    await advance(BURST_END_MS);
    expect(panel.reads() - before).toBe(STATUS_REFRESH_BURST_MS.length);
    // An offline server has no normal refresh.
    const after = panel.reads();
    await advance(4 * RESOURCE_REFRESH_MS);
    expect(panel.reads()).toBe(after);
  });

  // Coordinator: a crash loop must not stack parallel timers.
  it("restarts the burst on every change instead of stacking timers", async () => {
    fakeTimers();
    signIn();
    const panel = servePanel(makeServer({ runtime_state: "offline", last_exit: null }));
    const { ws } = await openPage("offline");
    await screen.findByRole("button", { name: "Start the server" });
    for (let loop = 0; loop < 3; loop += 1) {
      act(() => ws.receive({ type: "status", state: "starting" }));
      act(() => ws.receive({ type: "status", state: "running" }));
      act(() => ws.receive({ type: "status", state: "offline" }));
    }
    await settleImmediateReads();
    const before = panel.reads();
    await advance(BURST_END_MS);
    expect(panel.reads() - before).toBe(STATUS_REFRESH_BURST_MS.length);
  });

  // Review P3: nothing keeps polling a server the page no longer shows.
  it("stops the burst when the page moves to another server", async () => {
    fakeTimers();
    signIn();
    const panel = servePanel(makeServer({ id: SERVER_A, runtime_state: "running" }), [
      makeServer({ id: SERVER_B, name: "Survival", runtime_state: "running" }),
    ]);
    const { ws, router } = await openPage("running");
    act(() => ws.receive({ type: "status", state: "offline" }));
    await settleImmediateReads();
    const readsA = panel.reads(SERVER_A);

    await act(() => router.navigate({ to: "/servers/$serverId", params: { serverId: SERVER_B } }));
    await connectConsole("running", 2);
    await vi.waitFor(() => expect(panel.reads(SERVER_B)).toBeGreaterThan(0));
    const readsB = panel.reads(SERVER_B);
    await advance(BURST_END_MS);
    expect(panel.reads(SERVER_A)).toBe(readsA);
    // Server B's console reported no change, so B gets no burst either.
    expect(panel.reads(SERVER_B)).toBe(readsB);
  });
});

describe("the header follows the connected console (review G3 finding 3)", () => {
  const badge = () => document.querySelector("[data-process-state]");

  it("never says Offline while the console already takes commands", async () => {
    signIn();
    servePanel(makeServer({ runtime_state: "offline", last_exit: null }));
    const { ws } = await openPage("offline");
    expect(badge()).toHaveTextContent("Offline");
    act(() => ws.receive({ type: "status", state: "running" }));
    expect(await screen.findByRole("textbox", { name: /command/i })).toBeEnabled();
    // The panel still answers offline.
    expect(badge()).toHaveTextContent("Running");
    expect(document.querySelectorAll("[data-process-state]")).toHaveLength(1);
  });

  it("drops the uptime of a server the console reports as stopped", async () => {
    signIn();
    servePanel(makeResourceServer({ runtime_state: "running" }));
    const { ws } = await openPage("running");
    expect(document.querySelector('[data-fact="uptime"]')).not.toBeNull();
    act(() => ws.receive({ type: "status", state: "offline" }));
    expect(badge()).toHaveTextContent("Offline");
    expect(document.querySelector('[data-fact="uptime"]')).toBeNull();
  });

  it("goes back to the panel's state when the connection is lost", async () => {
    signIn();
    servePanel(makeServer({ runtime_state: "offline", last_exit: null }));
    const { ws } = await openPage("running");
    expect(badge()).toHaveTextContent("Running");
    act(() => ws.serverClose(1006));
    await waitFor(() => expect(badge()).toHaveTextContent("Offline"));
  });

  it.each([
    ["installing", { install_state: "running" }],
    ["suspended", { suspended: true }],
    ["transferring", { transferring: true }],
  ] as const)("keeps the panel's word while %s", async (_name, overrides) => {
    signIn();
    servePanel(
      makeServer({ runtime_state: "offline", last_exit: null, ...(overrides as Partial<Server>) }),
    );
    await openPage("running");
    expect(badge()).toHaveTextContent("Offline");
  });

  it("leaves the cached server as the panel sent it", async () => {
    signIn();
    servePanel(makeServer({ runtime_state: "offline", last_exit: null }));
    const { queryClient } = await openPage("running");
    expect(queryClient.getQueryData<Server>(serverKeys.detail(SERVER_A))?.runtime_state).toBe(
      "offline",
    );
  });
});
