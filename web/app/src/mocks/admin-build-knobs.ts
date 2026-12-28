// MOCK BUILDS ONLY. TASK-0592: the container settings of TASK-0508 as the panel
// treats them. Registered before the node and server handlers of panel.ts: the
// node PATCH stores the new fields and falls through; the server operations run
// the remaining handlers and complete their answer. The per-server overrides
// live in this module only and are gone after a reload.
import { getResponse, HttpHandler, type HttpResponse, type WebSocketHandler } from "msw";
import { labelProblem } from "@/features/admin-servers/container-model";
import {
  CONTAINER_DEFAULTS,
  CONTAINER_LIMITS,
  type ContainerNumberField,
  parseDnsServers,
} from "@/features/nodes/node-container-model";
import type { AdminServer, Node, NodeSettings, Schemas, Server } from "@/lib/api";
import type { CoreOpsContext } from "@/mocks/core-ops";
import { json, onGet, onPatch, onPost, problem, type RequestBody } from "@/mocks/http";

type NodeUpdate = RequestBody<"/api/application/nodes/{node_id}", "patch">;
type Overrides = NonNullable<AdminServer["container_settings"]>;

const NUMBERS = Object.keys(CONTAINER_LIMITS) as ContainerNumberField[];
const CONSOLE: readonly ContainerNumberField[] = [
  "console_lines_per_second",
  "console_backlog_lines",
];

function refused(pointer: string) {
  return problem("validation_failed", { errors: [{ pointer, code: "validation_failed" }] });
}

/** A node the mock treats as older than NodeLink v1.11 (compare admin-nodes.ts). */
function beforeV111(node: Node | undefined): boolean {
  return (
    node?.settings?.node_outdated === true || node?.name.toLowerCase().includes("legacy") === true
  );
}

/** The first refused container value of a create or resource request. */
function serverProblem(
  limits: Partial<Schemas["ServerLimits"]> | null | undefined,
  settings: Overrides | undefined,
): string | undefined {
  const outside = (value: number | undefined, min: number, max: number) =>
    value !== undefined && (!Number.isInteger(value) || value < min || value > max);
  if (outside(limits?.swap_mib, -1, 65_536)) return "/limits/swap_mib";
  if (outside(limits?.pids, 1, 32_768)) return "/limits/pids";
  if (outside(settings?.tmpfs_size_mib, 1, 4096)) return "/container_settings/tmpfs_size_mib";
  const labels = settings?.docker_labels ?? [];
  if (labels.length > 32) return "/container_settings/docker_labels";
  const index = labels.findIndex(
    (label, position) => labelProblem(label, labels.slice(0, position)) !== undefined,
  );
  if (index < 0) return undefined;
  const label = labels[index];
  const value = label !== undefined && labelProblem(label, labels.slice(0, index)) === "value";
  return `/container_settings/docker_labels/${index}/${value ? "value" : "key"}`;
}

export function createBuildKnobHandlers(
  ctx: CoreOpsContext,
  all: () => readonly (HttpHandler | WebSocketHandler)[],
): HttpHandler[] {
  const overrides: Record<string, Overrides> = {};
  /** What an accepted update changes in the container, until the node applied it. */
  const applying: Record<string, { settings: Overrides | undefined; memory: boolean }> = {};
  const root = () => ctx.signedIn() && ctx.user().root_admin;
  const findServer = (id: string) => ctx.servers().find((server) => server.id === id);
  const findNode = (id: string | undefined) => ctx.nodes().find((node) => node.id === id);

  /** The answer of the handlers after these. */
  async function answer(request: Request): Promise<HttpResponse<never>> {
    const rest = all().filter(
      (handler): handler is HttpHandler => handler instanceof HttpHandler && !own.includes(handler),
    );
    const response = (await getResponse(rest, request)) ?? problem("not_found");
    // msw types the answer of a handler list without its body; it is the later handler's own.
    return response as HttpResponse<never>;
  }

  /** The node applied the update: a running server still has its old container. */
  function settle(server: Server) {
    const change = applying[server.id];
    if (change === undefined || server.pending_resource_update != null) return;
    delete applying[server.id];
    if (change.settings !== undefined) overrides[server.id] = change.settings;
    if (server.runtime_state === "running") {
      server.restart_required = true;
      const fields = server.restart_required_fields ?? [];
      server.restart_required_fields =
        change.memory && !fields.includes("memory") ? [...fields, "memory"] : fields;
    }
    ctx.save();
  }
  const restartOf = (server: Server) => ({
    restart_required: server.restart_required ?? false,
    restart_required_fields: server.restart_required_fields ?? [],
  });

  const own: HttpHandler[] = [
    onPatch("/api/application/nodes/{node_id}", async ({ params, request }) => {
      const node = root() ? findNode(params.node_id) : undefined;
      if (node === undefined) return undefined;
      const body = (await request.clone().json()) as NodeUpdate;
      // A locked field: the handler of panel.ts refuses the whole update.
      if (node.remote_settings_locked_fields?.some((field) => (body[field] ?? null) !== null)) {
        return undefined;
      }
      const next: Partial<NodeSettings> = {};
      for (const field of NUMBERS) {
        const value = body[field];
        if (value === undefined || value === null) continue;
        const { min, max } = CONTAINER_LIMITS[field];
        if (!Number.isInteger(value) || value < min || value > max) return refused(`/${field}`);
        next[field] = value;
      }
      if (typeof body.tmpfs_exec === "boolean") next.tmpfs_exec = body.tmpfs_exec;
      if (typeof body.chown_on_start === "boolean") next.chown_on_start = body.chown_on_start;
      if (body.dns_servers !== undefined && body.dns_servers !== null) {
        const { servers, problem: refusal } = parseDnsServers(body.dns_servers.join("\n"));
        if (refusal !== undefined) return refused("/dns_servers");
        next.dns_servers = servers;
      }
      if (Object.keys(next).length === 0) return undefined;
      const changed = NUMBERS.filter(
        (field) => next[field] !== undefined && next[field] !== CONTAINER_DEFAULTS[field],
      );
      const custom =
        changed.length > 0 ||
        next.tmpfs_exec === true ||
        next.chown_on_start === true ||
        (next.dns_servers?.length ?? 0) > 0;
      if (beforeV111(node) && custom) {
        return problem("feature_unavailable", { detail: "node_outdated" });
      }
      // No daemon applies the console limits yet; the panel refuses them.
      if (changed.some((field) => CONSOLE.includes(field))) {
        return problem("feature_unavailable", { detail: "feature_unavailable" });
      }
      const settings = node.settings ?? {
        disk_overallocation_percent: 0,
        memory_overallocation_percent: 0,
        reserved_shared_cores: 1,
        memory_reserve_mib: 1024,
      };
      node.settings = { ...settings, ...next };
      ctx.save();
      return undefined;
    }),

    onPatch("/api/application/servers/{server_id}/resources", async ({ params, request }) => {
      const server = root() ? findServer(params.server_id) : undefined;
      if (server === undefined) return undefined;
      const body = await request.clone().json();
      const swap = body.limits?.swap_mib;
      const pids = body.limits?.pids;
      const settings = body.container_settings;
      const custom = swap !== undefined || pids !== undefined || settings !== undefined;
      if (custom) {
        const pointer = serverProblem(body.limits, settings);
        if (pointer !== undefined) return refused(pointer);
        if (beforeV111(findNode(server.node_id))) {
          return problem("feature_unavailable", { detail: "node_outdated" });
        }
      }
      if (body.limits === null && !custom) return undefined;
      const kept = {
        ...(server.limits.swap_mib !== undefined ? { swap_mib: server.limits.swap_mib } : {}),
        ...(server.limits.pids !== undefined ? { pids: server.limits.pids } : {}),
      };
      const sent = {
        ...body,
        limits: body.limits === null ? null : { ...kept, ...body.limits },
      };
      const response = await answer(new Request(request, { body: JSON.stringify(sent) }));
      if (response.ok && custom) {
        applying[server.id] = { settings, memory: swap !== undefined || pids !== undefined };
      }
      return response;
    }),

    onGet("/api/application/servers/{server_id}", async ({ params, request }) => {
      const server = root() ? findServer(params.server_id) : undefined;
      if (server === undefined) return undefined;
      const response = await answer(request);
      if (!response.ok) return response;
      settle(server);
      const body = (await response.json()) as AdminServer;
      const settings = overrides[server.id];
      return json({
        ...body,
        server: { ...body.server, ...restartOf(server) },
        ...(settings !== undefined ? { container_settings: settings } : {}),
      });
    }),

    onGet("/api/client/servers/{server_id}", async ({ params, request }) => {
      const server = root() ? findServer(params.server_id) : undefined;
      if (server === undefined) return undefined;
      const response = await answer(request);
      if (!response.ok) return response;
      settle(server);
      const body = (await response.json()) as Server;
      return json({ ...body, ...restartOf(server) });
    }),

    onPost("/api/application/servers", async ({ request }) => {
      if (!root()) return undefined;
      const body = await request.clone().json();
      const { swap_mib: swap, pids } = body.limits;
      const settings = body.container_settings;
      if (swap === undefined && pids === undefined && settings === undefined) return undefined;
      const pointer = serverProblem(body.limits, settings);
      if (pointer !== undefined) return refused(pointer);
      // Automatic placement passes over old nodes; without any other it says so.
      const nodes = body.deploy === undefined ? [findNode(body.node_id)] : ctx.nodes();
      if (nodes.every(beforeV111)) {
        return problem("feature_unavailable", { detail: "node_outdated" });
      }
      const response = await answer(request);
      if (response.ok && settings !== undefined) {
        const { id } = (await response.clone().json()) as Server;
        overrides[id] = settings;
      }
      return response;
    }),
  ];
  return own;
}
