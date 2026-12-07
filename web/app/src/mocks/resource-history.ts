import type { HttpHandler } from "msw";
import type { Schemas, Server } from "@/lib/api";
import { type CoreOpsContext, grantsOf, reachable } from "@/mocks/core-ops";
import { json, onGet, problem } from "@/mocks/http";

/** Observations with a CPU/network spike and a five-minute outage (TASK-0343). */
export function resourceHistory(
  server: Server,
  range: Schemas["ResourceHistoryRange"],
  now: number,
): Schemas["ResourceHistory"] {
  const minute = 60_000;
  const to = Math.floor(now / minute) * minute + minute;
  const count = range === "1h" ? 60 : range === "6h" ? 360 : 1440;
  const from = to - count * minute;
  const points: Schemas["ResourceHistoryPoint"][] = [];
  for (let index = 0; index < count; index++) {
    const age = count - index;
    if (age >= 20 && age < 25) continue;
    const spike = age === 45;
    points.push({
      t: new Date(from + index * minute).toISOString(),
      cpu_percent: spike ? 185 : 25 + 12 * Math.sin(index / 7),
      memory_bytes: Math.round(
        (0.55 + 0.05 * Math.sin(index / 19)) * server.limits.memory_mib * 2 ** 20,
      ),
      disk_bytes: 384 * 2 ** 20,
      rx_bytes_per_s: spike ? 6_000_000 : Math.round(120_000 + 35_000 * Math.sin(index / 5)),
      tx_bytes_per_s: spike ? 2_500_000 : Math.round(60_000 + 20_000 * Math.sin(index / 11)),
    });
  }
  return {
    interval_seconds: 60,
    from: new Date(from).toISOString(),
    to: new Date(to).toISOString(),
    points,
    limits: {
      cpu_percent: server.limits.unlimited?.cpu ? null : server.limits.cpu_percent,
      memory_bytes: server.limits.memory_mib * 2 ** 20,
      disk_bytes: server.limits.unlimited?.disk ? null : server.limits.disk_mib * 2 ** 20,
    },
  };
}

export function createResourceHistoryHandlers(
  ctx: CoreOpsContext,
  scenario: () => string,
): HttpHandler[] {
  function read(serverId: string, request: Request, application: boolean) {
    if (!ctx.signedIn()) return problem("unauthorized");
    const server = application
      ? ctx.servers().find((item) => item.id === serverId)
      : reachable(ctx, serverId);
    if (application && !ctx.user().root_admin && !ctx.adminOn?.("admin.servers.read")) {
      return problem("forbidden");
    }
    if (server === undefined) return problem("not_found");
    if (application) {
      if (!ctx.user().root_admin && !ctx.adminOn?.("admin.servers.read", server.node_id)) {
        return problem("not_found");
      }
    } else {
      if (!grantsOf(ctx, server).includes("server.console.read")) return problem("forbidden");
    }
    const range = new URL(request.url).searchParams.get("range");
    if (range !== "1h" && range !== "6h" && range !== "24h") {
      return problem("validation_failed", {
        errors: [{ pointer: "/range", code: "validation_failed" }],
      });
    }
    if (scenario() === "loading") return new Promise<never>(() => {});
    // TASK-0342: `usage-history-error` is the usage block's error state (e2e).
    if (scenario() === "error" || scenario() === "usage-history-error") return problem("internal");
    const history = resourceHistory(server, range, Date.parse(ctx.now()));
    if (scenario() === "empty") history.points = [];
    return json(history);
  }
  return [
    onGet("/api/client/servers/{server_id}/resources/history", ({ params, request }) =>
      read(params.server_id, request, false),
    ),
    onGet("/api/application/servers/{server_id}/resources/history", ({ params, request }) =>
      read(params.server_id, request, true),
    ),
  ];
}
