// MOCK BUILDS ONLY. TASK-0590: the `console-live` scenario. The console of Lobby
// sends two minutes of samples and then one every second, with block I/O, as a
// node with the faster stats does. A test takes over with the page event
// `halvo:mock-console`: its `detail` is a list of frames, sent as they are,
// and from then on nothing else is sent.
import type { ServerMessage, ServerStats } from "@halvo/ws-types";

export const CONSOLE_LIVE_SCENARIO = "console-live";
export const MOCK_CONSOLE_EVENT = "halvo:mock-console";

const GIB = 1024 ** 3;
const STEP_MS = 1_000;
const BACKLOG = 120;

/** The sample of second `second` (deterministic, so the counters only grow). */
export function liveFrame(second: number, at: number): ServerStats {
  const wave = Math.sin(second / 9) + 0.4 * Math.sin(second / 2.3);
  return {
    type: "stats",
    sampled_at: new Date(at).toISOString(),
    cpu_usage_permille: Math.round(1_900 + 500 * wave),
    memory_current_bytes: Math.round((5.4 + 0.2 * wave) * GIB),
    memory_max_bytes: 8 * GIB,
    network_rx_bytes: Math.round(1_400_000 * second + 300_000 * (1 + Math.sin(second / 5))),
    network_tx_bytes: Math.round(420_000 * second + 90_000 * (1 + Math.sin(second / 4))),
    disk_used_bytes: Math.round(6.2 * GIB) + second * 20_000,
    disk_state: "ok",
    block_io: {
      read_bytes: Math.round(260_000 * second + 60_000 * (1 + Math.sin(second / 6))),
      write_bytes: Math.round(3_100_000 * second + 800_000 * (1 + Math.sin(second / 7))),
    },
  };
}

interface Client {
  send: (data: string) => void;
  addEventListener: (type: "close", listener: () => void) => void;
}

export function startLiveConsole(client: Client): void {
  const send = (message: ServerMessage) => client.send(JSON.stringify(message));
  const start = Date.now() - BACKLOG * STEP_MS;
  let second = 0;
  for (; second <= BACKLOG; second += 1) send(liveFrame(second, start + second * STEP_MS));
  const timer = setInterval(() => {
    send(liveFrame(second, Date.now()));
    second += 1;
  }, STEP_MS);
  const drive = (event: Event) => {
    clearInterval(timer);
    for (const frame of (event as CustomEvent<ServerMessage[]>).detail) send(frame);
  };
  window.addEventListener(MOCK_CONSOLE_EVENT, drive);
  client.addEventListener("close", () => {
    clearInterval(timer);
    window.removeEventListener(MOCK_CONSOLE_EVENT, drive);
  });
}
