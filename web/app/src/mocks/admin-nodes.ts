// MOCK BUILDS ONLY. TASK-0593: the TASK-0509 node, allocation and database
// host operations of the admin UI. Registered before the older node and
// allocation handlers: the PATCH handlers store the new fields and then fall
// through (they read a clone of the body), so the older handlers keep their
// behaviour for every other field. The rest answers on its own.
import type { HttpHandler } from "msw";
import type { Database } from "@/features/databases/database-model";
import type { Node } from "@/lib/api";
import { type CoreOpsContext, grantsOf } from "@/mocks/core-ops";
import { json, onGet, onPatch, onPost, problem, type RequestBody } from "@/mocks/http";
import type { ScheduleDbMockState } from "@/mocks/schedules-databases";

type NodeUpdate = RequestBody<"/api/application/nodes/{node_id}", "patch">;

/** The defaults of the four NodeLink v1.12 overrides (contracts NodeSettings). */
const SFTP_DEFAULTS = {
  upload_limit_mib: 0,
  sftp_max_sessions_per_user_server: 4,
  sftp_max_authenticating_connections_per_ip: 8,
  sftp_key_only: false,
} as const;
type SftpField = keyof typeof SFTP_DEFAULTS;
const SFTP_FIELDS = Object.keys(SFTP_DEFAULTS) as SftpField[];

/** The mock pages the host database list in small pages so "Load more" shows. */
const HOST_DATABASE_PAGE = 2;

function controlChars(text: string): boolean {
  for (const char of text) {
    const code = char.codePointAt(0) ?? 0;
    if (code <= 0x1f || (code >= 0x7f && code <= 0x9f)) return true;
  }
  return false;
}

function fieldError(pointer: string) {
  return problem("validation_failed", { errors: [{ pointer, code: "validation_failed" }] });
}

/** A node the mock treats as older than NodeLink v1.12: it reports node_outdated, or is named so. */
function beforeV112(node: Node): boolean {
  return node.settings?.node_outdated === true || node.name.toLowerCase().includes("legacy");
}

export function createAdminNodeHandlers(
  ctx: CoreOpsContext,
  scheduleDb: () => ScheduleDbMockState,
): HttpHandler[] {
  const admin = () => ctx.signedIn() && ctx.user().root_admin;
  const findNode = (id: string) => ctx.nodes().find((node) => node.id === id);

  return [
    // TASK-0509: description, public, SFTP alias, CPU and the v1.12 overrides.
    onPatch("/api/application/nodes/{node_id}", async ({ params, request }) => {
      if (!admin()) return undefined;
      const node = findNode(params.node_id);
      if (node === undefined) return undefined;
      const body = (await request.clone().json()) as NodeUpdate;
      if (typeof body.description === "string") {
        if ([...body.description].length > 500 || controlChars(body.description)) {
          return fieldError("/description");
        }
      }
      if (typeof body.sftp_alias === "string") {
        const alias = body.sftp_alias;
        if (alias.length === 0 || alias.length > 253 || /\s/.test(alias) || controlChars(alias)) {
          return fieldError("/sftp_alias");
        }
      }
      const cpu = body.cpu_capacity_percent;
      if (cpu !== undefined && (!Number.isInteger(cpu) || cpu < 0 || cpu > 25_600)) {
        return fieldError("/cpu_capacity_percent");
      }
      const over = body.cpu_overallocation_percent;
      if (over !== undefined && (!Number.isInteger(over) || over < 0 || over > 1000)) {
        return fieldError("/cpu_overallocation_percent");
      }
      // A non-default v1.12 override for an older node: refuse the whole update.
      const overrides = SFTP_FIELDS.filter(
        (field) => body[field] !== undefined && body[field] !== null,
      );
      if (beforeV112(node) && overrides.some((field) => body[field] !== SFTP_DEFAULTS[field])) {
        return problem("feature_unavailable", { detail: "node_outdated" });
      }
      if ("description" in body) node.description = body.description ?? null;
      if (typeof body.public === "boolean") node.public = body.public;
      if ("sftp_alias" in body) node.sftp_alias = body.sftp_alias ?? null;
      if (cpu !== undefined) node.cpu_capacity_percent = cpu;
      if (over !== undefined) node.cpu_overallocation_percent = over;
      if (overrides.length > 0) {
        const settings = node.settings ?? {
          disk_overallocation_percent: 0,
          memory_overallocation_percent: 0,
          reserved_shared_cores: 1,
          memory_reserve_mib: 1024,
        };
        node.settings = {
          ...settings,
          ...Object.fromEntries(overrides.map((field) => [field, body[field]])),
        };
      }
      ctx.save();
      // The older handler applies the remaining fields and answers with the node.
      return undefined;
    }),

    // TASK-0509: show_port and is_locked; the older handler stores the alias.
    onPatch(
      "/api/application/nodes/{node_id}/allocations/{allocation_id}",
      async ({ params, request }) => {
        if (!admin()) return undefined;
        const allocation = ctx
          .core()
          .allocations.find((a) => a.id === params.allocation_id && a.node_id === params.node_id);
        if (allocation === undefined) return undefined;
        const body = await request.clone().json();
        if (typeof body.show_port === "boolean") allocation.show_port = body.show_port;
        if (typeof body.is_locked === "boolean") allocation.is_locked = body.is_locked;
        return undefined;
      },
    ),

    // bulkUpdateNodeAllocationIP: all free ports of old_ip move, or none.
    onPatch("/api/application/nodes/{node_id}/allocations/ip", async ({ params, request }) => {
      if (!admin()) return problem("forbidden");
      if (findNode(params.node_id) === undefined) return problem("not_found");
      const { old_ip: from, new_ip: to } = await request.json();
      if (to.trim() === "" || to === from) return fieldError("/new_ip");
      const all = ctx.core().allocations.filter((a) => a.node_id === params.node_id);
      const moving = all.filter((a) => a.ip === from);
      if (moving.some((a) => a.server_id !== null || a.held_by_server_id !== null)) {
        return problem("allocation_in_use");
      }
      const taken = new Set(all.filter((a) => a.ip === to).map((a) => a.port));
      const wildcard = to === "0.0.0.0" || to === "::";
      if (wildcard || moving.some((a) => taken.has(a.port))) return problem("allocation_conflict");
      for (const allocation of moving) allocation.ip = to;
      ctx.save();
      return json({ updated: moving.length });
    }),

    // sendNodePowerAction: every eligible server or none.
    onPost("/api/application/nodes/{node_id}/power", async ({ params, request }) => {
      if (!admin()) return problem("forbidden");
      const node = findNode(params.node_id);
      if (node === undefined) return problem("not_found");
      if (node.status !== "online") return problem("node_offline");
      const { action } = await request.json();
      const core = ctx.core();
      const servers = ctx
        .servers()
        .filter((server) => server.node_id === node.id && core.deletion[server.id] === undefined);
      const targets = servers.filter((server) =>
        action === "start"
          ? server.runtime_state === "offline"
          : action === "restart"
            ? server.runtime_state === "running" || server.runtime_state === "offline"
            : server.runtime_state !== "offline",
      );
      if (targets.some((server) => server.suspended === true)) {
        return problem("server_suspended");
      }
      const permission =
        action === "kill" ? "server.power.stop" : (`server.power.${action}` as const);
      if (targets.some((server) => !grantsOf(ctx, server).includes(permission))) {
        return problem("forbidden");
      }
      for (const server of targets) ctx.queuePower(server, action);
      ctx.save();
      return json({ queued: targets.length }, 202);
    }),

    // listDatabaseHostDatabases: the host's databases, orphans last, no credentials.
    onGet("/api/application/database-hosts/{host_id}/databases", ({ params, request }) => {
      if (!admin()) return problem("forbidden");
      const state = scheduleDb();
      const host = state.hosts.find((candidate) => candidate.id === params.host_id);
      if (host === undefined) return problem("not_found");
      const linked = Object.entries(state.databases).flatMap(([serverId, databases]) =>
        databases
          .filter((database) => database.host_id === host.id)
          .map((database) => ({ database, server_id: serverId as string | null })),
      );
      const orphans = state.orphans
        .filter((orphan) => orphan.host_id === host.id)
        .map((orphan) => ({
          database: {
            id: orphan.id,
            host_id: host.id,
            host_name: host.name,
            host_address: host.display_address,
            port: host.port,
            schema: orphan.schema,
            username: orphan.username,
            remote: "%",
            max_connections: 0,
            state: "orphaned",
            error_type: orphan.last_error_type,
            current_operation_id: orphan.current_operation_id,
            created_at: orphan.orphaned_at,
          } satisfies Database,
          server_id: null,
        }));
      const rows = [...linked, ...orphans];
      const query = new URL(request.url).searchParams;
      const limit = Math.min(HOST_DATABASE_PAGE, Number(query.get("limit") ?? 25));
      const start = Number(query.get("cursor") ?? 0);
      const end = start + limit;
      return json({
        data: rows.slice(start, end),
        next_cursor: end < rows.length ? String(end) : null,
      });
    }),
  ];
}
