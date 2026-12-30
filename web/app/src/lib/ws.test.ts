import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, type ConsoleToken } from "@/lib/api";
import {
  type ConnectionState,
  ConsoleSocket,
  PROBE_AFTER_FAILURES,
  parseServerMessage,
  RECONNECT_INITIAL_MS,
  RECONNECT_MAX_MS,
  TOKEN_REFRESH_LEAD_MS,
  validateCommandLine,
} from "@/lib/ws";
import { consoleSessionFrames, makeConsoleToken } from "@/mocks/fixtures";
import { FakeWebSocket } from "@/test/fake-websocket";

const { noteNodeSocketOpened } = vi.hoisted(() => ({ noteNodeSocketOpened: vi.fn() }));
vi.mock("@/lib/node-trust", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/lib/node-trust")>()),
  noteNodeSocketOpened,
}));

const NOW = Date.parse("2026-11-23T10:00:00Z");

function setup(fetchToken: () => Promise<ConsoleToken>) {
  const states: ConnectionState[] = [];
  const messages: unknown[] = [];
  const socket = new ConsoleSocket({
    fetchToken,
    onMessage: (message) => messages.push(message),
    onStateChange: (state) => states.push(state),
    isFinalTokenError: (error) => error instanceof ApiError && error.status === 403,
    createSocket: (url) => new FakeWebSocket(url),
    now: () => Date.now(),
  });
  return { socket, states, messages };
}

describe("ConsoleSocket (AC-46 console, 05 §3)", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(NOW);
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  // AC: SPEC-0001 AC-46
  it("sends auth first, then replays the daemon frames in order", async () => {
    const fetchToken = vi.fn(() => Promise.resolve(makeConsoleToken()));
    const { socket, states, messages } = setup(fetchToken);
    socket.start();
    await vi.advanceTimersByTimeAsync(0);

    const ws = FakeWebSocket.latest();
    expect(ws.url).toBe(makeConsoleToken().socket_url);
    ws.open();
    expect(ws.sentMessages).toEqual([{ type: "auth", token: "EXAMPLE.console.token" }]);

    for (const frame of consoleSessionFrames) ws.receive(frame);
    expect(messages).toEqual(consoleSessionFrames);
    expect(states.at(-1)).toEqual({ kind: "open" });
    expect(socket.canCommand).toBe(true);
    socket.dispose();
  });

  // AC: SPEC-0001 AC-46
  it("requests a new token and re-sends auth on the same connection 2 min before expiry", async () => {
    let issued = 0;
    const fetchToken = vi.fn(() => {
      issued += 1;
      return Promise.resolve(
        makeConsoleToken({
          token: `EXAMPLE.token.${issued}`,
          expires_at: new Date(Date.now() + 10 * 60_000).toISOString(),
        }),
      );
    });
    const { socket } = setup(fetchToken);
    socket.start();
    await vi.advanceTimersByTimeAsync(0);
    const ws = FakeWebSocket.latest();
    ws.open();
    ws.receive({ type: "auth_ok", expires_at: "2026-11-23T10:10:00Z", perms: [] });

    // One millisecond before the refresh point nothing happens.
    await vi.advanceTimersByTimeAsync(10 * 60_000 - TOKEN_REFRESH_LEAD_MS - 1);
    expect(fetchToken).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(fetchToken).toHaveBeenCalledTimes(2);
    expect(ws.sentMessages).toEqual([
      { type: "auth", token: "EXAMPLE.token.1" },
      { type: "auth", token: "EXAMPLE.token.2" },
    ]);
    expect(FakeWebSocket.instances).toHaveLength(1);
    socket.dispose();
  });

  /** A console whose first token is for node-1; the refreshed one is for `next`. */
  async function openUntilRefresh(next: string, createSocket?: (url: string) => FakeWebSocket) {
    let issued = 0;
    const fetchToken = vi.fn(async () => {
      issued += 1;
      return makeConsoleToken({
        token: `EXAMPLE.token.${issued}`,
        ...(issued > 1 ? { socket_url: next } : {}),
      });
    });
    const states: ConnectionState[] = [];
    const socket = new ConsoleSocket({
      fetchToken,
      onMessage: () => {},
      onStateChange: (state) => states.push(state),
      createSocket: createSocket ?? ((url) => new FakeWebSocket(url)),
      probeNode: () => Promise.resolve(false),
    });
    socket.start();
    await vi.advanceTimersByTimeAsync(0);
    const first = FakeWebSocket.latest();
    first.open();
    first.receive({ type: "auth_ok", expires_at: "2026-11-23T10:10:00Z", perms: [] });
    states.length = 0;
    await vi.advanceTimersByTimeAsync(10 * 60_000 - TOKEN_REFRESH_LEAD_MS);
    return { socket, states, first, fetchToken };
  }
  const MOVED = "wss://fsn-1.example.net:8443/api/servers/srv_01jd0000000000000000000001/console";

  // Task: TASK-0704 AC-03
  it("changes to the new address when the node has moved, and the old one gets no new token", async () => {
    const { socket, states, first, fetchToken } = await openUntilRefresh(MOVED);
    expect(first.sentMessages).toEqual([{ type: "auth", token: "EXAMPLE.token.1" }]);
    expect(first.closedByClient).toBe(1000);
    expect(FakeWebSocket.instances).toHaveLength(2);
    const second = FakeWebSocket.latest();
    expect(second.url).toBe(MOVED);
    second.open();
    expect(second.sentMessages).toEqual([{ type: "auth", token: "EXAMPLE.token.2" }]);
    second.receive({ type: "auth_ok", expires_at: "2026-11-23T10:18:00Z", perms: [] });
    expect(states).toEqual([{ kind: "connecting" }, { kind: "open" }]);
    // The end of the old connection is not one of the new.
    first.serverClose(1006);
    expect(states).toHaveLength(2);
    expect(fetchToken).toHaveBeenCalledTimes(2);
    socket.dispose();
  });

  // Task: TASK-0704 AC-03
  it("names the new address when the page's policy refuses it", async () => {
    let created = 0;
    const { socket, states, first } = await openUntilRefresh(MOVED, (url) => {
      created += 1;
      if (created > 1) throw new DOMException("The operation is insecure.", "SecurityError");
      return new FakeWebSocket(url);
    });
    await vi.advanceTimersByTimeAsync(RECONNECT_MAX_MS);
    expect(states.at(-1)).toEqual({
      kind: "closed",
      untrustedNode: { origin: "https://fsn-1.example.net:8443" },
    });
    expect(first.sentMessages).toEqual([{ type: "auth", token: "EXAMPLE.token.1" }]);
    socket.dispose();
  });

  // AC: SPEC-0001 AC-46
  it("reconnects with exponential backoff after a network close and a new token each time", async () => {
    const fetchToken = vi.fn(() => Promise.resolve(makeConsoleToken()));
    const { socket, states } = setup(fetchToken);
    socket.start();
    await vi.advanceTimersByTimeAsync(0);

    const delays: number[] = [];
    for (let attempt = 0; attempt < 7; attempt += 1) {
      FakeWebSocket.latest().serverClose(1006);
      const last = states.at(-1);
      expect(last?.kind).toBe("reconnecting");
      if (last?.kind === "reconnecting") delays.push(last.inMs);
      await vi.advanceTimersByTimeAsync(last?.kind === "reconnecting" ? last.inMs : 0);
    }
    expect(delays).toEqual([1000, 2000, 4000, 8000, 16000, RECONNECT_MAX_MS, RECONNECT_MAX_MS]);
    expect(fetchToken).toHaveBeenCalledTimes(8);
    expect(FakeWebSocket.instances).toHaveLength(8);

    // A successful auth resets the backoff.
    const ws = FakeWebSocket.latest();
    ws.open();
    ws.receive({ type: "auth_ok", expires_at: "2026-11-23T10:10:00Z", perms: [] });
    ws.serverClose(1001);
    expect(states.at(-1)).toEqual({ kind: "reconnecting", inMs: RECONNECT_INITIAL_MS });
    socket.dispose();
  });

  // AC: SPEC-0001 AC-46
  it.each([4400, 4401, 4403, 4410, 1009])("does not reconnect after close %i", async (code) => {
    const fetchToken = vi.fn(() => Promise.resolve(makeConsoleToken()));
    const { socket, states } = setup(fetchToken);
    socket.start();
    await vi.advanceTimersByTimeAsync(0);
    FakeWebSocket.latest().open();
    FakeWebSocket.latest().serverClose(code);
    expect(states.at(-1)).toEqual({ kind: "closed", closeCode: code });
    await vi.advanceTimersByTimeAsync(RECONNECT_MAX_MS * 2);
    expect(FakeWebSocket.instances).toHaveLength(1);
    socket.dispose();
  });

  // AC: SPEC-0001 AC-46
  it("stops on a final token error and retries a transient one", async () => {
    const forbidden = setup(() => Promise.reject(new ApiError(403, undefined)));
    forbidden.socket.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(forbidden.states.at(-1)?.kind).toBe("closed");

    const flaky = setup(() => Promise.reject(new TypeError("network down")));
    flaky.socket.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(flaky.states.at(-1)).toMatchObject({ kind: "reconnecting", inMs: 1000 });
    expect((flaky.states.at(-1) as { cause?: unknown }).cause).toBeInstanceOf(TypeError);
    flaky.socket.dispose();
  });

  // AC: SPEC-0001 AC-46
  it("validates commands against the contract limits before sending", async () => {
    const { socket } = setup(() => Promise.resolve(makeConsoleToken()));
    expect(socket.sendCommand("say hi")).toBe("not_connected");
    socket.start();
    await vi.advanceTimersByTimeAsync(0);
    const ws = FakeWebSocket.latest();
    ws.open();

    expect(socket.sendCommand("")).toBe("empty");
    expect(socket.sendCommand("a".repeat(2049))).toBe("too_long");
    // 683 × "€" (3 bytes) = 2049 bytes: the limit counts UTF-8 bytes, not characters.
    expect(socket.sendCommand("€".repeat(683))).toBe("too_long");
    expect(socket.sendCommand("say\u0007hi")).toBe("control_characters");
    expect(socket.sendCommand("say\u007fhi")).toBe("control_characters");
    expect(socket.sendCommand("a".repeat(2048))).toBeUndefined();
    expect(socket.sendCommand("say hello")).toBeUndefined();
    expect(ws.sentMessages.slice(1)).toEqual([
      { type: "command", line: "a".repeat(2048) },
      { type: "command", line: "say hello" },
    ]);
    socket.dispose();
  });

  // AC: SPEC-0001 AC-46
  it("keeps the token out of storage", async () => {
    const { socket } = setup(() => Promise.resolve(makeConsoleToken()));
    socket.start();
    await vi.advanceTimersByTimeAsync(0);
    FakeWebSocket.latest().open();
    expect(JSON.stringify({ ...window.localStorage })).not.toContain("EXAMPLE.console.token");
    expect(JSON.stringify({ ...window.sessionStorage })).not.toContain("EXAMPLE.console.token");
    expect(FakeWebSocket.latest().url).not.toContain("EXAMPLE.console.token");
    socket.dispose();
  });
});

describe("ConsoleSocket: self-signed node certificate (audit J-03, SPEC-0012 D52)", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(NOW);
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  function setupProbe(probeNode: (origin: string) => Promise<boolean>) {
    const states: ConnectionState[] = [];
    const socket = new ConsoleSocket({
      fetchToken: () => Promise.resolve(makeConsoleToken()),
      onMessage: () => {},
      onStateChange: (state) => states.push(state),
      createSocket: (url) => new FakeWebSocket(url),
      probeNode,
    });
    return { socket, states };
  }

  async function failBeforeOpen(states: ConnectionState[], times: number) {
    for (let attempt = 0; attempt < times; attempt += 1) {
      FakeWebSocket.latest().serverClose(1006);
      await vi.advanceTimersByTimeAsync(0);
      const last = states.at(-1);
      if (last?.kind !== "reconnecting") return;
      await vi.advanceTimersByTimeAsync(last.inMs);
    }
  }

  it("stops reconnecting and names the node origin when the node cannot be reached securely", async () => {
    const probeNode = vi.fn(() => Promise.resolve(false));
    const { socket, states } = setupProbe(probeNode);
    socket.start();
    await vi.advanceTimersByTimeAsync(0);

    await failBeforeOpen(states, PROBE_AFTER_FAILURES - 1);
    expect(probeNode).not.toHaveBeenCalled();
    FakeWebSocket.latest().serverClose(1006);
    await vi.advanceTimersByTimeAsync(0);

    expect(probeNode).toHaveBeenCalledExactlyOnceWith("https://node-1.example.com:8443");
    expect(states.at(-1)).toEqual({
      kind: "closed",
      untrustedNode: { origin: "https://node-1.example.com:8443" },
    });
    const sockets = FakeWebSocket.instances.length;
    await vi.advanceTimersByTimeAsync(RECONNECT_MAX_MS * 3);
    expect(FakeWebSocket.instances).toHaveLength(sockets);
    socket.dispose();
  });

  it("tells node-trust which node origin a console socket reached (TASK-0255)", async () => {
    const { socket } = setupProbe(() => Promise.resolve(true));
    noteNodeSocketOpened.mockClear();
    socket.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(noteNodeSocketOpened).not.toHaveBeenCalled();
    FakeWebSocket.latest().open();
    expect(noteNodeSocketOpened).toHaveBeenCalledExactlyOnceWith(makeConsoleToken().socket_url);
    socket.dispose();
  });

  it("keeps reconnecting with backoff when the node answers the probe", async () => {
    const probeNode = vi.fn(() => Promise.resolve(true));
    const { socket, states } = setupProbe(probeNode);
    socket.start();
    await vi.advanceTimersByTimeAsync(0);

    await failBeforeOpen(states, PROBE_AFTER_FAILURES + 3);
    expect(states.at(-1)?.kind).toBe("connecting");
    expect(FakeWebSocket.instances).toHaveLength(PROBE_AFTER_FAILURES + 4);
    expect(states.some((state) => state.kind === "closed")).toBe(false);
    expect(probeNode).toHaveBeenCalledTimes(1);
    // TASK-0760: only the waits after the probe say that the certificate is fine.
    const waits = states.filter((state) => state.kind === "reconnecting");
    expect(waits.map((state) => state.nodeAnswered ?? false)).toEqual(
      waits.map((_, index) => index >= PROBE_AFTER_FAILURES - 1),
    );
    socket.dispose();
  });

  it("does not probe after a connection that was open, and counts from zero again", async () => {
    const probeNode = vi.fn(() => Promise.resolve(false));
    const { socket, states } = setupProbe(probeNode);
    socket.start();
    await vi.advanceTimersByTimeAsync(0);
    await failBeforeOpen(states, PROBE_AFTER_FAILURES - 1);
    const ws = FakeWebSocket.latest();
    ws.open();
    ws.receive({ type: "auth_ok", expires_at: "2026-11-23T10:10:00Z", perms: [] });
    ws.serverClose(1006);
    await vi.advanceTimersByTimeAsync(RECONNECT_INITIAL_MS);
    FakeWebSocket.latest().serverClose(1006);
    await vi.advanceTimersByTimeAsync(0);
    expect(probeNode).not.toHaveBeenCalled();
    expect(states.at(-1)?.kind).toBe("reconnecting");
    socket.dispose();
  });

  // Task: TASK-0704 AC-03
  it("ends the same way when the browser refuses the address with an exception", async () => {
    // WebKit and Firefox throw when the page's policy does not name the node.
    const states: ConnectionState[] = [];
    const createSocket = vi.fn(() => {
      throw new DOMException("The operation is insecure.", "SecurityError");
    });
    const socket = new ConsoleSocket({
      fetchToken: () => Promise.resolve(makeConsoleToken()),
      onMessage: () => {},
      onStateChange: (state) => states.push(state),
      createSocket,
      probeNode: () => Promise.resolve(false),
    });
    socket.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(states.at(-1)?.kind).toBe("reconnecting");
    await vi.advanceTimersByTimeAsync(RECONNECT_MAX_MS);
    expect(createSocket).toHaveBeenCalledTimes(PROBE_AFTER_FAILURES);
    expect(states.at(-1)).toEqual({
      kind: "closed",
      untrustedNode: { origin: "https://node-1.example.com:8443" },
    });
    socket.dispose();
  });

  // Task: TASK-0704 AC-03
  it("counts an error before the connection opened, which Chromium sends without a close", async () => {
    const { socket, states } = setupProbe(() => Promise.resolve(false));
    socket.start();
    await vi.advanceTimersByTimeAsync(0);
    const error = () => FakeWebSocket.latest().onerror?.(new Event("error"));
    // An error and its close are one failure.
    error();
    FakeWebSocket.latest().serverClose(1006);
    await vi.advanceTimersByTimeAsync(RECONNECT_INITIAL_MS);
    expect(FakeWebSocket.instances).toHaveLength(2);
    error();
    await vi.advanceTimersByTimeAsync(0);
    expect(states.map((state) => state.kind)).toEqual([
      "connecting",
      "reconnecting",
      "connecting",
      "connecting",
      "closed",
    ]);
    socket.dispose();
  });

  it("never probes a cleartext development node", async () => {
    const probeNode = vi.fn(() => Promise.resolve(false));
    const states: ConnectionState[] = [];
    const socket = new ConsoleSocket({
      fetchToken: () =>
        Promise.resolve(makeConsoleToken({ socket_url: "ws://127.0.0.1:8443/console" })),
      onMessage: () => {},
      onStateChange: (state) => states.push(state),
      createSocket: (url) => new FakeWebSocket(url),
      probeNode,
    });
    socket.start();
    await vi.advanceTimersByTimeAsync(0);
    await failBeforeOpen(states, PROBE_AFTER_FAILURES + 1);
    expect(probeNode).not.toHaveBeenCalled();
    socket.dispose();
  });
});

describe("validateCommandLine", () => {
  it("accepts printable lines up to 2048 bytes", () => {
    expect(validateCommandLine("list")).toBeUndefined();
    expect(validateCommandLine("ä".repeat(1024))).toBeUndefined();
    expect(validateCommandLine("ä".repeat(1025))).toBe("too_long");
    expect(validateCommandLine("tab\there")).toBe("control_characters");
  });
});

describe("parseServerMessage", () => {
  it("drops frames that do not match the generated types", () => {
    expect(parseServerMessage("not json")).toBeUndefined();
    expect(parseServerMessage(JSON.stringify({ type: "unknown" }))).toBeUndefined();
    expect(parseServerMessage(JSON.stringify({ type: "output", lines: "x" }))).toBeUndefined();
    expect(
      parseServerMessage(JSON.stringify({ type: "status", state: "exploded" })),
    ).toBeUndefined();
    expect(parseServerMessage(new ArrayBuffer(4))).toBeUndefined();
    for (const frame of consoleSessionFrames) {
      expect(parseServerMessage(JSON.stringify(frame))).toEqual(frame);
    }
  });
});

describe("parseServerMessage: feature_detected (SPEC-0013 D35)", () => {
  const parse = (frame: object) =>
    parseServerMessage(JSON.stringify({ type: "feature_detected", ...frame }));

  // Task: TASK-0572 AC-01
  it("keeps the Hytale code and nothing else of params", () => {
    expect(
      parse({ feature: "hytale_oauth", params: { user_code: "ABCD-EFGH", url: "https://evil" } }),
    ).toEqual({
      type: "feature_detected",
      feature: "hytale_oauth",
      params: { user_code: "ABCD-EFGH" },
    });
    expect(parse({ feature: "eula", params: { user_code: "ABCD-EFGH" } })).toEqual({
      type: "feature_detected",
      feature: "eula",
    });
  });

  // Task: TASK-0572 AC-01
  it.each([
    undefined,
    null,
    "ABCD-EFGH",
    {},
    { user_code: "" },
    { user_code: 1234 },
    { user_code: "ABCD&next=x" },
    { user_code: "ABCD\n" },
    { user_code: "A".repeat(33) },
  ])("drops an invalid code but keeps the feature: %j", (params) => {
    expect(parse({ feature: "hytale_oauth", params })).toEqual({
      type: "feature_detected",
      feature: "hytale_oauth",
    });
  });
});

describe("parseServerMessage (SPEC-0014 D2, D13, D57, D60)", () => {
  const stats = {
    type: "stats",
    sampled_at: "2026-11-27T10:00:00Z",
    cpu_usage_permille: 1250,
    memory_current_bytes: 512,
    memory_max_bytes: 1024,
    network_rx_bytes: 10,
    network_tx_bytes: 20,
    disk_used_bytes: 30,
    disk_state: "ok",
  } as const;
  const pull = {
    type: "pull_progress",
    operation_id: "fop_01jd0000000000000000000001",
    state: "running",
    received_bytes: 100,
    total_bytes: -1,
    error_type: "",
  } as const;

  it("keeps valid stats, console state, pull progress and install frames", () => {
    expect(parseServerMessage(JSON.stringify(stats))).toEqual(stats);
    expect(
      parseServerMessage(JSON.stringify({ type: "console_state", state: "detached" })),
    ).toEqual({ type: "console_state", state: "detached" });
    expect(parseServerMessage(JSON.stringify(pull))).toEqual(pull);
    expect(parseServerMessage(JSON.stringify({ type: "install_state", state: "running" }))).toEqual(
      {
        type: "install_state",
        state: "running",
      },
    );
    expect(
      parseServerMessage(JSON.stringify({ type: "install_output", lines: ["<b>step</b>"] })),
    ).toEqual({ type: "install_output", lines: ["<b>step</b>"] });
  });

  // Task: TASK-0590 AC-01
  it("keeps the disk counters of a stats frame, and the frame without unusable ones", () => {
    const block_io = { read_bytes: 0, write_bytes: Number.MAX_SAFE_INTEGER };
    expect(parseServerMessage(JSON.stringify({ ...stats, block_io }))).toEqual({
      ...stats,
      block_io,
    });
    for (const bad of [
      null,
      7,
      [],
      {},
      { read_bytes: 1 },
      { read_bytes: 1, write_bytes: -1 },
      { read_bytes: 1.5, write_bytes: 1 },
      { read_bytes: "1", write_bytes: 1 },
      { read_bytes: 1, write_bytes: Number.MAX_SAFE_INTEGER + 1 },
    ]) {
      expect(parseServerMessage(JSON.stringify({ ...stats, block_io: bad }))).toEqual(stats);
    }
  });

  it("drops stats and progress frames out of the contract's ranges", () => {
    for (const bad of [
      { ...stats, cpu_usage_permille: -1 },
      { ...stats, memory_current_bytes: 1.5 },
      { ...stats, disk_state: "full" },
      { ...stats, sampled_at: "yesterday" },
      { ...stats, network_rx_bytes: "10" },
      { ...pull, operation_id: "op_1" },
      { ...pull, total_bytes: -2 },
      { ...pull, state: "paused" },
      { ...pull, error_type: "Bad Code" },
      { type: "console_state", state: "lost" },
      { type: "install_state", state: "pending" },
      { type: "install_output", lines: [1] },
      // The contract's bounds (review N3): 1–256 lines of at most 65 536 bytes.
      { type: "install_output", lines: [] },
      { type: "install_output", lines: Array.from({ length: 257 }, () => "x") },
      { type: "install_output", lines: ["x".repeat(65_537)] },
    ]) {
      expect(parseServerMessage(JSON.stringify(bad))).toBeUndefined();
    }
  });
});
