// MOCK BUILDS ONLY: the SPEC-0014 parity remainder (TASK-0137) for the
// MSW-backed preview — node stats, the install-log token, the install log and
// the install stream WebSocket, and the admin runtime policy. The `parity`
// scenario (panel.ts) seeds the states; this module answers the new routes.
import type { ServerMessage } from "@halvo/ws-types";
import { type HttpHandler, HttpResponse, type WebSocketHandler, ws } from "msw";
import type { Node, Schemas, Server } from "@/lib/api";
import { daemonProblem, onDaemonGet } from "@/mocks/daemon-http";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { NO_HISTORY_NODE_ID, scenarioSamples } from "@/mocks/nodes-scenarios";

type CrashPolicy = Schemas["CrashPolicy"];

/** The admin-only runtime policy per server (in memory; a reload starts at the defaults). */
const runtimePolicy = new Map<string, { crash_policy: CrashPolicy; io_weight: number }>();

export function policyOf(serverId: string) {
  return (
    runtimePolicy.get(serverId) ?? {
      crash_policy: { enabled: true, clean_exit_is_crash: true },
      io_weight: 500,
    }
  );
}

export function setPolicy(
  serverId: string,
  change: Partial<{ crash_policy: CrashPolicy; io_weight: number }>,
): void {
  runtimePolicy.set(serverId, { ...policyOf(serverId), ...change });
}

/** The full install log of the mock (hidden values already redacted, SPEC-0002 D41). */
export const INSTALL_LOG_LINES = [
  "Halvo installer: starting",
  "Downloading server.jar from https://example.com/paper.jar",
  "Writing eula.txt",
  "RCON_PASSWORD=[redacted]",
  "<b>this is text, not HTML</b>",
  "Install finished with exit code 0",
];

/** The panel's hour of node samples, one every 10 s (D57). */
const SAMPLE_COUNT = 360;
/** An outlier 58 minutes ago: outside the account's 5-minute graph period. */
const OUTLIER_INDEX = 12;

/** Node samples of the last hour, one every 10 s (D57), with one old CPU outlier. */
function nodeSamples(): Schemas["NodeStatsSample"][] {
  const end = Math.floor(Date.now() / 10_000) * 10_000;
  const total = 16 * 1024 ** 3;
  return Array.from({ length: SAMPLE_COUNT }, (_, index) => {
    const at = end - (SAMPLE_COUNT - 1 - index) * 10_000;
    return {
      sampled_at: new Date(at).toISOString(),
      cpu_usage_permille: index === OUTLIER_INDEX ? 3900 : 800 + ((index * 137) % 900),
      memory_total_bytes: total,
      memory_available_bytes: total - (6 + (index % 5)) * 1024 ** 3,
      data_capacity_bytes: 500 * 1000 ** 3,
      data_free_bytes: (320 - Math.floor(index / 10)) * 1000 ** 3,
    };
  });
}

/** Three console stats frames ending now (D57): cumulative network counters grow. */
export function statsFrames(): ServerMessage[] {
  const end = Date.now();
  return [0, 1, 2].map((index) => ({
    type: "stats",
    sampled_at: new Date(end - (2 - index) * 10_000).toISOString(),
    cpu_usage_permille: [420, 1350, 870][index] ?? 0,
    memory_current_bytes: (1200 + index * 150) * 1_000_000,
    memory_max_bytes: 4_294_967_296,
    network_rx_bytes: 1_000_000 + index * 2_500_000,
    network_tx_bytes: 500_000 + index * 800_000,
    disk_used_bytes: 2_400_000_000 + index * 1_000_000,
    disk_state: "ok",
  }));
}

export interface ParityContext {
  wsOrigin: string;
  signedIn: () => boolean;
  findServer: (id: string) => Server | undefined;
  /** TASK-0280: the node, for per-node samples and the 501 case of the node scenarios. */
  findNode?: (id: string) => Node | undefined;
  /** Whether the signed-in user holds `permission` on `nodeId`. */
  adminOn: (
    permission: "admin.servers.install_log" | "admin.nodes.read",
    nodeId: string,
  ) => boolean;
}

const INSTALL_TOKEN = /^EXAMPLE\.mock-install\.(srv_[0-9a-z]{26})\.\d+$/;

export function createParityHandlers(ctx: ParityContext): (HttpHandler | WebSocketHandler)[] {
  let counter = 0;
  const stream = ws.link(
    new RegExp(`^${ctx.wsOrigin}/mock-daemon/api/servers/[^/]+/install/stream$`),
  );
  return [
    onGet("/api/application/nodes/{node_id}/stats", ({ params }) => {
      if (!ctx.signedIn()) return problem("unauthorized");
      if (!ctx.adminOn("admin.nodes.read", params.node_id)) return problem("forbidden");
      const node = ctx.findNode?.(params.node_id);
      if (node?.id === NO_HISTORY_NODE_ID) return problem("not_implemented");
      const seeded = node !== undefined ? scenarioSamples(node, SAMPLE_COUNT) : undefined;
      return json({ node_id: params.node_id, samples: seeded ?? nodeSamples() });
    }),
    onPost("/api/client/servers/{server_id}/install-log-token", ({ params }) => {
      if (!ctx.signedIn()) return problem("unauthorized");
      const server = ctx.findServer(params.server_id);
      if (server === undefined) return problem("not_found");
      if (!ctx.adminOn("admin.servers.install_log", server.node_id)) return problem("forbidden");
      if (server.node_outdated === true) return problem("feature_unavailable");
      counter += 1;
      const origin = new URL(ctx.wsOrigin.replace(/^ws/, "http")).origin;
      return json({
        token: `EXAMPLE.mock-install.${server.id}.${counter}`,
        expires_at: new Date(Date.now() + 600_000).toISOString(),
        log_url: `${origin}/api/servers/${server.id}/install/log`,
        socket_url: `${ctx.wsOrigin}/mock-daemon/api/servers/${server.id}/install/stream`,
      });
    }),
    onDaemonGet("/api/servers/{server_id}/install/log", ({ params, request }) => {
      const match = INSTALL_TOKEN.exec(
        request.headers.get("Authorization")?.replace(/^Bearer /, "") ?? "",
      );
      if (match === null || match[1] !== params.server_id) return daemonProblem("token_invalid");
      const server = ctx.findServer(params.server_id);
      if (server?.install_state === "pending") return daemonProblem("install_log_missing");
      return new HttpResponse(`${INSTALL_LOG_LINES.join("\n")}\n`, {
        headers: { "Content-Type": "text/plain; charset=utf-8", ETag: '"install-1"' },
      });
    }),
    stream.addEventListener("connection", ({ client }) => {
      const serverId = client.url.pathname.split("/")[4] ?? "";
      const send = (message: ServerMessage) => client.send(JSON.stringify(message));
      client.addEventListener("message", (event) => {
        if (typeof event.data !== "string") return;
        const message = JSON.parse(event.data) as { type: string; token?: string };
        const match = INSTALL_TOKEN.exec(message.token ?? "");
        if (message.type !== "auth" || match === null || match[1] !== serverId) {
          client.close(4401, "auth failed");
          return;
        }
        send({
          type: "auth_ok",
          expires_at: new Date(Date.now() + 600_000).toISOString(),
          perms: [],
        });
        send({ type: "install_state", state: "succeeded" });
        send({ type: "install_output", lines: INSTALL_LOG_LINES });
      });
    }),
  ];
}
