// The SPEC-0005 part of the MSW-backed preview (TASK-0045): allocations, the
// admin server list and lifecycle, subusers, startup and settings. Typed from
// the generated client like panel.ts; behavior follows SPEC-0005 closely enough
// to drive the UI, not to replace the panel's own tests.
import { allPermissions, type Permission, permissions } from "@halvo/permissions";
import type { HttpHandler } from "msw";
import type {
  Allocation,
  AllocationRef,
  EggRecord,
  Node,
  Server,
  ServerAllocation,
  Subuser,
  User,
  UserDirectoryEntry,
} from "@/lib/api";
import { makeAllocation, makeDirectoryUser, makeSubuser } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { policyOf, setPolicy } from "@/mocks/parity";

export interface CoreOpsState {
  allocations: Allocation[];
  /** Subuser memberships per server, with the member's user ID (never sent). */
  subusers: Record<string, (Subuser & { user_id: string })[]>;
  allocationLimit: Record<string, number | null>;
  forceOutgoing: Record<string, boolean>;
  externalId: Record<string, string | null>;
  customImage: Record<string, string | null>;
  deletion: Record<string, { state: "pending" | "failed" | "forced"; polls: number }>;
  users: UserDirectoryEntry[];
}

const SERVER_KEYS = allPermissions.filter((key) => permissions[key].scope === "server");
const LOBBY = "srv_01jd0000000000000000000001";
const SURVIVAL = "srv_01jd0000000000000000000002";

function allocationId(n: number): string {
  return `alloc_01jd${String(n).padStart(22, "0")}`;
}

/** The seed of the `servers`, `subuser` and `suspended` scenarios. */
export function initialCoreOps(withServers: boolean): CoreOpsState {
  const allocations: Allocation[] = withServers
    ? [
        makeAllocation({
          id: allocationId(1),
          port: 25565,
          server_id: LOBBY,
          server_name: "Lobby",
          held_by_server_id: LOBBY,
          primary: true,
          notes: "Java Edition",
        }),
        makeAllocation({
          id: allocationId(2),
          port: 19132,
          server_id: LOBBY,
          server_name: "Lobby",
          held_by_server_id: LOBBY,
          notes: "Bedrock-Spieler über Geyser mit sehr langer Notiz zur Weiterleitung",
        }),
        makeAllocation({
          id: allocationId(3),
          ip: "203.0.113.6",
          port: 25565,
          alias: null,
          server_id: SURVIVAL,
          server_name: "Survival-Weltenbummler-Hauptserver-mit-sehr-langem-Namen",
          primary: true,
        }),
        ...[25566, 25567, 25568].map((port, index) =>
          makeAllocation({ id: allocationId(4 + index), port }),
        ),
        makeAllocation({ id: allocationId(7), ip: "2001:db8::5", port: 25565, alias: null }),
      ]
    : [];
  return {
    allocations,
    subusers: withServers
      ? {
          [LOBBY]: [
            {
              ...makeSubuser({ id: "sub_01jd0000000000000000000001" }),
              user_id: "usr_01jd0000000000000000000002",
              email: "player@example.com",
            },
            {
              ...makeSubuser({
                id: "sub_01jd0000000000000000000002",
                email: "moderatorin.fuer.die.weltenbummler-community@beispiel-hosting.example",
                permissions: [
                  "server.console.read",
                  "server.console.command",
                  "server.power.start",
                  "server.power.stop",
                  "server.power.restart",
                  "server.files.read",
                ],
              }),
              user_id: "usr_01jd0000000000000000000005",
            },
          ],
        }
      : {},
    allocationLimit: withServers ? { [LOBBY]: 3 } : {},
    forceOutgoing: {},
    externalId: withServers ? { [LOBBY]: "whmcs-1042" } : {},
    customImage: {},
    deletion: {},
    users: [
      makeDirectoryUser({
        id: "usr_01jd0000000000000000000001",
        username: "admin",
        email: "admin@example.com",
        root_admin: true,
      }),
      makeDirectoryUser(),
      makeDirectoryUser({
        id: "usr_01jd0000000000000000000005",
        username: "moderatorin",
        email: "moderatorin.fuer.die.weltenbummler-community@beispiel-hosting.example",
        setup_pending: true,
      }),
      // SPEC-0010 (TASK-0095, admin.ts): a suspended user and one the admin does not dominate.
      ...(withServers
        ? [
            makeDirectoryUser({
              id: "usr_01jd0000000000000000000007",
              username: "gesperrt",
              email: "gesperrt@example.com",
            }),
            makeDirectoryUser({
              id: "usr_01jd0000000000000000000008",
              username: "betreiberin-frankfurt",
              email: "betreiberin.frankfurt@example.com",
            }),
          ]
        : []),
    ],
  };
}

export interface CoreOpsContext {
  core: () => CoreOpsState;
  user: () => User;
  signedIn: () => boolean;
  servers: () => Server[];
  nodes: () => Node[];
  eggs: () => EggRecord[];
  values: () => Record<string, Record<string, string>>;
  nextId: (prefix: string) => string;
  save: () => void;
  now: () => string;
  /** Queues the mock power steps of a command (panel.ts). */
  queuePower: (server: Server, action: "start" | "stop" | "restart" | "kill") => string;
  queueInstall: (server: Server) => string;
  /** A role holder's admin key on `nodeId` (any node when undefined, SPEC-0010 D27); root is `user().root_admin`. */
  adminOn?: (permission: Permission, nodeId?: string) => boolean;
}

/** The caller's membership on a server, if any. */
function membership(ctx: CoreOpsContext, server: Server) {
  return (ctx.core().subusers[server.id] ?? []).find((sub) => sub.user_id === ctx.user().id);
}

/** D15 for the mock: root admin and owner hold every server key; subusers their set. */
export function grantsOf(ctx: CoreOpsContext, server: Server): string[] {
  const user = ctx.user();
  if (ctx.core().deletion[server.id] !== undefined) return [];
  let grants: string[];
  if (user.root_admin || server.owner_id === user.id) grants = [...SERVER_KEYS];
  else {
    const member = membership(ctx, server);
    if (member === undefined) return [];
    grants = ["server.details.read", ...member.permissions];
  }
  if (server.suspended === true && !user.root_admin) return ["server.details.read"];
  return grants;
}

function primaryRef(ctx: CoreOpsContext, serverId: string): AllocationRef | null {
  const primary = ctx.core().allocations.find((a) => a.server_id === serverId && a.primary);
  return primary === undefined
    ? null
    : { id: primary.id, ip: primary.ip, port: primary.port, alias: primary.alias };
}

/** The server as the caller sees it (D43 effective_permissions, D22 access). */
export function present(ctx: CoreOpsContext, server: Server): Server {
  const user = ctx.user();
  const member = membership(ctx, server);
  const access: Server["access"] =
    server.owner_id === user.id ? "owner" : member !== undefined ? "subuser" : "admin";
  return {
    ...server,
    access,
    subuser_id: member?.id ?? null,
    effective_permissions: grantsOf(ctx, server),
    primary_allocation: primaryRef(ctx, server.id),
    description: server.description ?? "",
    suspended: server.suspended ?? false,
    config_pending_restart: server.config_pending_restart ?? false,
  };
}

/** A server the caller can reach through the client API (D21: 404 otherwise). */
export function reachable(ctx: CoreOpsContext, id: string): Server | undefined {
  const server = ctx.servers().find((candidate) => candidate.id === id);
  if (server === undefined) return undefined;
  return grantsOf(ctx, server).length > 0 ? server : undefined;
}

function toServerAllocation(server: Server, a: Allocation): ServerAllocation {
  return {
    id: a.id,
    ip: a.ip,
    port: a.port,
    alias: a.alias,
    notes: a.notes,
    primary: a.primary,
    running: a.held_by_server_id === server.id,
  };
}

function serverAllocations(ctx: CoreOpsContext, server: Server): ServerAllocation[] {
  return ctx
    .core()
    .allocations.filter((a) => a.server_id === server.id)
    .sort((a, b) => Number(b.primary) - Number(a.primary) || a.port - b.port)
    .map((a) => ({
      id: a.id,
      ip: a.ip,
      port: a.port,
      alias: a.alias,
      notes: a.notes,
      primary: a.primary,
      running: a.held_by_server_id === server.id,
    }));
}

/** Marks a running server as needing a restart for a daemon-relevant change (D7). */
function bump(server: Server) {
  server.generation = (server.generation ?? 1) + 1;
  if (server.runtime_state === "running" || server.runtime_state === "starting") {
    server.config_pending_restart = true;
  }
}

/** The extra AdminServer fields of SPEC-0005. */
export function adminExtras(ctx: CoreOpsContext, server: Server) {
  const core = ctx.core();
  const deletion = core.deletion[server.id];
  return {
    external_id: core.externalId[server.id] ?? null,
    allocations: serverAllocations(ctx, server),
    allocation_limit: core.allocationLimit[server.id] ?? null,
    force_outgoing_ip: core.forceOutgoing[server.id] ?? false,
    custom_image: core.customImage[server.id] ?? null,
    deletion:
      deletion === undefined
        ? null
        : {
            state: deletion.state,
            error_type: deletion.state === "failed" ? "urn:halvo:problem:runtime_failed" : null,
          },
    generation: server.generation ?? 1,
  };
}

/** Advances a pending deletion; returns false once the server row is gone. */
export function advanceDeletion(ctx: CoreOpsContext, server: Server): boolean {
  const core = ctx.core();
  const deletion = core.deletion[server.id];
  if (deletion === undefined || deletion.state === "failed") return true;
  if (deletion.polls > 0) {
    deletion.polls -= 1;
    return true;
  }
  // "fail-delete" in the name keeps the deletion failed (error state).
  if (server.name.toLowerCase().includes("fail-delete") && deletion.state === "pending") {
    deletion.state = "failed";
    return true;
  }
  for (const allocation of core.allocations) {
    if (allocation.server_id === server.id || allocation.held_by_server_id === server.id) {
      allocation.server_id = null;
      allocation.server_name = null;
      allocation.held_by_server_id = null;
      allocation.primary = false;
      allocation.notes = null;
    }
  }
  delete core.subusers[server.id];
  delete core.deletion[server.id];
  const servers = ctx.servers();
  servers.splice(servers.indexOf(server), 1);
  return false;
}

export function createCoreOpsHandlers(ctx: CoreOpsContext): HttpHandler[] {
  const unauthorized = () => problem("unauthorized");
  const admin = () => ctx.signedIn() && ctx.user().root_admin;
  const deny = () => (ctx.signedIn() ? problem("forbidden") : unauthorized());
  const node = (id: string) => ctx.nodes().find((candidate) => candidate.id === id);
  const adminServer = (id: string) => ctx.servers().find((candidate) => candidate.id === id);
  /** D21 + D30: 404 without any grant, 409 when suspended for a mutation, 403 without the key. */
  const client = (id: string, permission: string, mutation: boolean) => {
    if (!ctx.signedIn()) return { error: unauthorized() } as const;
    const server = reachable(ctx, id);
    if (server === undefined) return { error: problem("not_found") } as const;
    if (mutation && server.suspended === true)
      return { error: problem("server_suspended") } as const;
    if (!grantsOf(ctx, server).includes(permission))
      return { error: problem("forbidden") } as const;
    return { server } as const;
  };

  return [
    // --- Node allocations (§ Behavior 1) ---------------------------------------------
    onGet("/api/application/nodes/{node_id}/allocations", ({ params, request }) => {
      if (!admin()) return deny();
      if (node(params.node_id) === undefined) return problem("not_found");
      const query = new URL(request.url).searchParams;
      const ip = query.get("ip");
      const port = query.get("port");
      const assigned = query.get("assigned");
      const data = ctx
        .core()
        .allocations.filter(
          (a) =>
            a.node_id === params.node_id &&
            (ip === null || a.ip === ip) &&
            (port === null || String(a.port) === port) &&
            (assigned === null || (a.server_id !== null) === (assigned === "true")),
        )
        .sort((a, b) => a.ip.localeCompare(b.ip) || a.port - b.port);
      return json({ data, next_cursor: null });
    }),
    onPost("/api/application/nodes/{node_id}/allocations", async ({ params, request }) => {
      if (!admin()) return deny();
      if (node(params.node_id) === undefined) return problem("not_found");
      const body = await request.json();
      const ip = body.ip.trim();
      if (ip === "::1" || ip.startsWith("fe80") || ip === "") {
        return problem("validation_failed", {
          errors: [{ pointer: "/ip", code: "validation_failed" }],
        });
      }
      const ports: number[] = [];
      for (const [index, entry] of body.ports.entries()) {
        const [from, to] = entry.split("-").map(Number);
        const start = from ?? 0;
        const end = to ?? start;
        if (start < 1024 || end > 65535 || end < start || start === 8443) {
          return problem("validation_failed", {
            errors: [{ pointer: `/ports/${index}`, code: "validation_failed" }],
          });
        }
        for (let p = start; p <= end; p += 1) ports.push(p);
      }
      const core = ctx.core();
      const wildcard = ip === "0.0.0.0" || ip === "::";
      const sameFamily = (a: Allocation) => a.ip.includes(":") === ip.includes(":");
      const conflict = core.allocations.some(
        (a) =>
          a.node_id === params.node_id &&
          sameFamily(a) &&
          ports.includes(a.port) &&
          a.ip !== ip &&
          (wildcard || a.ip === "0.0.0.0" || a.ip === "::"),
      );
      if (conflict) return problem("allocation_conflict");
      let created = 0;
      let skipped = 0;
      for (const port of ports) {
        if (
          core.allocations.some(
            (a) => a.node_id === params.node_id && a.ip === ip && a.port === port,
          )
        ) {
          skipped += 1;
          continue;
        }
        core.allocations.push(
          makeAllocation({
            id: ctx.nextId("alloc"),
            node_id: params.node_id,
            ip,
            port,
            alias: body.alias,
          }),
        );
        created += 1;
      }
      ctx.save();
      return json({ created, skipped }, 201);
    }),
    onPatch(
      "/api/application/nodes/{node_id}/allocations/{allocation_id}",
      async ({ params, request }) => {
        if (!admin()) return deny();
        const allocation = ctx
          .core()
          .allocations.find((a) => a.id === params.allocation_id && a.node_id === params.node_id);
        if (allocation === undefined) return problem("not_found");
        allocation.alias = (await request.json()).alias;
        ctx.save();
        return json(allocation);
      },
    ),
    onDelete("/api/application/nodes/{node_id}/allocations/{allocation_id}", ({ params }) => {
      if (!admin()) return deny();
      const core = ctx.core();
      const allocation = core.allocations.find(
        (a) => a.id === params.allocation_id && a.node_id === params.node_id,
      );
      if (allocation === undefined) return problem("not_found");
      if (allocation.server_id !== null || allocation.held_by_server_id !== null) {
        return problem("allocation_in_use");
      }
      core.allocations.splice(core.allocations.indexOf(allocation), 1);
      ctx.save();
      return new Response(null, { status: 204 });
    }),
    onPost("/api/application/nodes/{node_id}/allocations/delete", async ({ params, request }) => {
      if (!admin()) return deny();
      const body = await request.json();
      const core = ctx.core();
      const targets = core.allocations.filter(
        (a) =>
          a.node_id === params.node_id &&
          (body.ids?.includes(a.id) === true || (body.ip !== null && a.ip === body.ip)),
      );
      if (targets.some((a) => a.server_id !== null || a.held_by_server_id !== null)) {
        return problem("allocation_in_use");
      }
      core.allocations = core.allocations.filter((a) => !targets.includes(a));
      ctx.save();
      return json({ deleted: targets.length });
    }),

    // --- Admin servers (D22–D32) -------------------------------------------------------
    onGet("/api/application/servers", ({ request }) => {
      // D4: a node-restricted role holder lists only its nodes' servers.
      const onNode = (nodeId: string) =>
        admin() || (ctx.signedIn() && (ctx.adminOn?.("admin.servers.read", nodeId) ?? false));
      if (!admin() && !(ctx.signedIn() && (ctx.adminOn?.("admin.servers.read") ?? false))) {
        return deny();
      }
      const query = new URL(request.url).searchParams;
      const text = (query.get("query") ?? "").trim().toLowerCase();
      const nodeId = query.get("node_id");
      const ownerId = query.get("owner_id");
      const eggId = query.get("egg_id");
      // TASK-0321: the contract's state filter (the states may overlap).
      const state = query.get("state");
      const inState = (server: Server): boolean => {
        switch (state) {
          case null:
            return true;
          case "transitioning":
            return server.runtime_state === "starting" || server.runtime_state === "stopping";
          case "installing":
            return server.install_state === "pending" || server.install_state === "running";
          case "suspended":
            return server.suspended ?? false;
          default:
            return server.runtime_state === state;
        }
      };
      const core = ctx.core();
      const data = ctx
        .servers()
        .filter((server) => core.deletion[server.id]?.state !== "forced")
        .filter((server) => onNode(server.node_id))
        .filter((server) => nodeId === null || server.node_id === nodeId)
        .filter((server) => ownerId === null || server.owner_id === ownerId)
        .filter((server) => eggId === null || server.egg_id === eggId)
        .filter(inState)
        .filter((server) => {
          if (text === "") return true;
          const primary = primaryRef(ctx, server.id);
          return (
            server.name.toLowerCase().includes(text) ||
            server.id.startsWith(text) ||
            (core.externalId[server.id] ?? "").toLowerCase() === text ||
            (primary !== null && `${primary.ip}:${primary.port}` === text)
          );
        })
        .map((server) => ({
          id: server.id,
          name: server.name,
          node_id: server.node_id,
          owner_id: server.owner_id,
          external_id: core.externalId[server.id] ?? null,
          primary_allocation: primaryRef(ctx, server.id),
          runtime_state: server.runtime_state,
          suspended: server.suspended ?? false,
          effective_icon_updated_at: server.effective_icon_updated_at ?? null,
          deletion_state: core.deletion[server.id]?.state ?? null,
        }));
      return json({ data, next_cursor: null });
    }),
    onPatch("/api/application/servers/{server_id}/details", async ({ params, request }) => {
      if (!admin()) return deny();
      const server = adminServer(params.server_id);
      if (server === undefined) return problem("not_found");
      const body = await request.json();
      const core = ctx.core();
      if (body.name !== undefined && (body.name.trim() === "" || body.name.length > 64)) {
        return problem("validation_failed", {
          errors: [{ pointer: "/name", code: "validation_failed" }],
        });
      }
      if (
        body.external_id !== undefined &&
        body.external_id !== null &&
        Object.entries(core.externalId).some(
          ([id, value]) => id !== server.id && value === body.external_id,
        )
      ) {
        return problem("conflict", { errors: [{ pointer: "/external_id", code: "conflict" }] });
      }
      if (body.owner_id !== undefined && !core.users.some((user) => user.id === body.owner_id)) {
        return problem("validation_failed", {
          errors: [{ pointer: "/owner_id", code: "validation_failed" }],
        });
      }
      if (body.name !== undefined) server.name = body.name;
      if (body.description !== undefined) server.description = body.description;
      // SPEC-0014 D1 (TASK-0137): the crash policy is stored with the admin details.
      if (body.crash_policy !== undefined)
        setPolicy(server.id, { crash_policy: body.crash_policy });
      if (body.external_id !== undefined) core.externalId[server.id] = body.external_id;
      if (body.owner_id !== undefined) {
        server.owner_id = body.owner_id;
        core.subusers[server.id] = (core.subusers[server.id] ?? []).filter(
          (sub) => sub.user_id !== body.owner_id,
        );
      }
      ctx.save();
      return json({
        id: server.id,
        name: server.name,
        description: server.description ?? "",
        external_id: core.externalId[server.id] ?? null,
        owner_id: server.owner_id,
        crash_policy: policyOf(server.id).crash_policy,
      });
    }),
    onPatch("/api/application/servers/{server_id}/allocations", async ({ params, request }) => {
      if (!admin()) return deny();
      const server = adminServer(params.server_id);
      if (server === undefined) return problem("not_found");
      const body = await request.json();
      if (body.expected_generation !== (server.generation ?? 1)) return problem("conflict");
      const core = ctx.core();
      for (const [index, id] of body.add_ids.entries()) {
        const allocation = core.allocations.find((a) => a.id === id);
        if (allocation === undefined || allocation.node_id !== server.node_id) {
          return problem("validation_failed", {
            errors: [{ pointer: `/add_ids/${index}`, code: "validation_failed" }],
          });
        }
        if (allocation.server_id !== null || allocation.held_by_server_id !== null) {
          return problem("allocation_in_use");
        }
      }
      for (const id of body.remove_ids) {
        const allocation = core.allocations.find((a) => a.id === id && a.server_id === server.id);
        if (allocation !== undefined) {
          allocation.server_id = null;
          allocation.server_name = null;
          allocation.primary = false;
          allocation.notes = null;
        }
      }
      for (const id of body.add_ids) {
        const allocation = core.allocations.find((a) => a.id === id);
        if (allocation !== undefined) {
          allocation.server_id = server.id;
          allocation.server_name = server.name;
        }
      }
      if (body.primary_id !== undefined) {
        for (const a of core.allocations)
          if (a.server_id === server.id) a.primary = a.id === body.primary_id;
      }
      const primary = core.allocations.find((a) => a.server_id === server.id && a.primary);
      if (
        body.force_outgoing_ip === true &&
        (primary === undefined ||
          primary.ip === "0.0.0.0" ||
          primary.ip === "::" ||
          primary.ip.startsWith("127."))
      ) {
        return problem("validation_failed", {
          errors: [{ pointer: "/force_outgoing_ip", code: "validation_failed" }],
        });
      }
      if (body.allocation_limit !== undefined)
        core.allocationLimit[server.id] = body.allocation_limit;
      if (body.force_outgoing_ip !== undefined)
        core.forceOutgoing[server.id] = body.force_outgoing_ip;
      bump(server);
      ctx.save();
      return json({
        generation: server.generation ?? 1,
        allocations: serverAllocations(ctx, server),
        allocation_limit: core.allocationLimit[server.id] ?? null,
        force_outgoing_ip: core.forceOutgoing[server.id] ?? false,
      });
    }),
    onPatch("/api/application/servers/{server_id}/startup", async ({ params, request }) => {
      if (!admin()) return deny();
      const server = adminServer(params.server_id);
      if (server === undefined) return problem("not_found");
      const body = await request.json();
      if (body.expected_generation !== (server.generation ?? 1)) return problem("conflict");
      if (
        body.egg_id !== undefined &&
        body.egg_id !== server.egg_id &&
        server.runtime_state !== "offline"
      ) {
        return problem("server_must_be_offline");
      }
      const egg = ctx.eggs().find((candidate) => candidate.id === (body.egg_id ?? server.egg_id));
      if (egg === undefined) {
        return problem("validation_failed", {
          errors: [{ pointer: "/egg_id", code: "validation_failed" }],
        });
      }
      for (const [name, value] of Object.entries(body.variables ?? {})) {
        if (value.includes("invalid")) {
          return problem("validation_failed", {
            errors: [{ pointer: `/variables/${name}`, code: "validation_failed" }],
          });
        }
      }
      const core = ctx.core();
      // SPEC-0013 D1, D3, D32(3) (TASK-0125): the network mode needs an offline
      // server, a macvlan pool on its node and no forced outgoing IP.
      if (
        body.network_mode !== undefined &&
        body.network_mode !== (server.network_mode ?? "bridge")
      ) {
        if (server.runtime_state !== "offline") return problem("server_must_be_offline");
        if (body.network_mode === "macvlan") {
          const node = ctx.nodes().find((candidate) => candidate.id === server.node_id);
          if (node?.settings?.macvlan === undefined || node.settings.macvlan === null) {
            return problem("macvlan_unavailable");
          }
          if (core.forceOutgoing[server.id] === true) return problem("force_outgoing_ip_macvlan");
        }
        server.network_mode = body.network_mode;
      }
      if (body.egg_id !== undefined) server.egg_id = body.egg_id;
      if (body.custom_image !== undefined) {
        core.customImage[server.id] = body.custom_image;
      } else if (body.image_label !== undefined) {
        core.customImage[server.id] = null;
        server.image_label = body.image_label;
      }
      if (body.startup_label !== undefined) server.startup_label = body.startup_label;
      const values = ctx.values();
      values[server.id] = { ...(values[server.id] ?? {}), ...(body.variables ?? {}) };
      const reinstall = body.reinstall === true ? ctx.queueInstall(server) : null;
      bump(server);
      ctx.save();
      return json({
        generation: server.generation ?? 1,
        egg_id: server.egg_id ?? egg.id,
        image_label: core.customImage[server.id] != null ? null : (server.image_label ?? null),
        custom_image: core.customImage[server.id] ?? null,
        startup_label: server.startup_label ?? "",
        reinstall_command_id: reinstall,
        network_mode: server.network_mode ?? "bridge",
      });
    }),
    onPost("/api/application/servers/{server_id}/suspension", async ({ params, request }) => {
      const key = "admin.servers.suspend";
      if (!admin() && !(ctx.signedIn() && (ctx.adminOn?.(key) ?? false))) return deny();
      const server = adminServer(params.server_id);
      if (server === undefined) return problem("not_found");
      // D4: another node's server does not exist for a node-restricted admin.
      if (!admin() && !(ctx.adminOn?.(key, server.node_id) ?? false)) return problem("not_found");
      if (ctx.core().deletion[server.id] !== undefined) return problem("server_deleting");
      const { suspended } = await request.json();
      let stop: string | null = null;
      if (suspended && server.suspended !== true && server.runtime_state !== "offline") {
        stop = ctx.queuePower(server, "stop");
      }
      server.suspended = suspended;
      server.generation = (server.generation ?? 1) + 1;
      ctx.save();
      return json({ suspended, generation: server.generation, stop_command_id: stop });
    }),
    onPost("/api/application/servers/{server_id}/install-state", async ({ params, request }) => {
      if (!admin()) return deny();
      const server = adminServer(params.server_id);
      if (server === undefined) return problem("not_found");
      if (server.install_state === "pending" || server.install_state === "running") {
        return problem("server_installing");
      }
      const { installed } = await request.json();
      server.install_state = installed ? "succeeded" : "failed";
      server.install_error_type = installed ? null : "urn:halvo:problem:install_state_overridden";
      ctx.save();
      return json({
        install_state: server.install_state,
        install_error_type: server.install_error_type,
      });
    }),
    onDelete("/api/application/servers/{server_id}", ({ params, request }) => {
      if (!admin()) return deny();
      const server = adminServer(params.server_id);
      if (server === undefined) return problem("not_found");
      const force = new URL(request.url).searchParams.get("force") === "true";
      const core = ctx.core();
      if (force) {
        for (const allocation of core.allocations) {
          if (allocation.server_id === server.id) {
            allocation.server_id = null;
            allocation.server_name = null;
            allocation.primary = false;
            allocation.notes = null;
          }
        }
        delete core.subusers[server.id];
        core.deletion[server.id] = { state: "forced", polls: 3 };
      } else {
        core.deletion[server.id] = { state: "pending", polls: 2 };
      }
      ctx.save();
      return json({ command_id: ctx.nextId("cmd") }, 202);
    }),
    // `GET /api/application/users` lives in admin.ts (SPEC-0010 D8 filters).

    // --- Client allocations (§ Behavior 2.3) ---------------------------------------------
    onGet("/api/client/servers/{server_id}/allocations", ({ params }) => {
      const found = client(params.server_id, "server.allocations.read", false);
      if ("error" in found) return found.error;
      return json({ data: serverAllocations(ctx, found.server) });
    }),
    onPost("/api/client/servers/{server_id}/allocations", ({ params }) => {
      const found = client(params.server_id, "server.allocations.create", true);
      if ("error" in found) return found.error;
      const server = found.server;
      const core = ctx.core();
      const own = core.allocations.filter((a) => a.server_id === server.id);
      const primary = own.find((a) => a.primary);
      const range = ctx.nodes().find((n) => n.id === server.node_id)?.auto_allocation ?? null;
      if (primary === undefined || range === null || !range.enabled) {
        return problem("auto_allocation_unavailable");
      }
      const limit = core.allocationLimit[server.id] ?? null;
      if (limit === null || own.length >= limit) return problem("allocation_limit_reached");
      const free = core.allocations.find(
        (a) =>
          a.node_id === server.node_id &&
          a.ip === primary.ip &&
          a.server_id === null &&
          a.held_by_server_id === null &&
          a.port >= range.port_start &&
          a.port <= range.port_end,
      );
      if (free === undefined) return problem("auto_allocation_unavailable");
      free.server_id = server.id;
      free.server_name = server.name;
      bump(server);
      ctx.save();
      return json(
        {
          id: free.id,
          ip: free.ip,
          port: free.port,
          alias: free.alias,
          notes: null,
          primary: false,
          running: false,
        },
        201,
      );
    }),
    onPatch(
      "/api/client/servers/{server_id}/allocations/{allocation_id}",
      async ({ params, request }) => {
        const found = client(params.server_id, "server.allocations.update", true);
        if ("error" in found) return found.error;
        const allocation = ctx
          .core()
          .allocations.find(
            (a) => a.id === params.allocation_id && a.server_id === found.server.id,
          );
        if (allocation === undefined) return problem("not_found");
        const { notes } = await request.json();
        if (notes !== null && notes.length > 256) {
          return problem("validation_failed", {
            errors: [{ pointer: "/notes", code: "validation_failed" }],
          });
        }
        allocation.notes = notes;
        ctx.save();
        return json(toServerAllocation(found.server, allocation));
      },
    ),
    onPost("/api/client/servers/{server_id}/allocations/{allocation_id}/primary", ({ params }) => {
      const found = client(params.server_id, "server.allocations.update", true);
      if ("error" in found) return found.error;
      const core = ctx.core();
      const allocation = core.allocations.find(
        (a) => a.id === params.allocation_id && a.server_id === found.server.id,
      );
      if (allocation === undefined) return problem("not_found");
      for (const a of core.allocations)
        if (a.server_id === found.server.id) a.primary = a === allocation;
      bump(found.server);
      ctx.save();
      return json(toServerAllocation(found.server, allocation));
    }),
    onDelete("/api/client/servers/{server_id}/allocations/{allocation_id}", ({ params }) => {
      const found = client(params.server_id, "server.allocations.delete", true);
      if ("error" in found) return found.error;
      const allocation = ctx
        .core()
        .allocations.find((a) => a.id === params.allocation_id && a.server_id === found.server.id);
      if (allocation === undefined) return problem("not_found");
      if (allocation.primary) return problem("conflict");
      allocation.server_id = null;
      allocation.server_name = null;
      allocation.notes = null;
      bump(found.server);
      ctx.save();
      return new Response(null, { status: 204 });
    }),

    // --- Subusers (§ Behavior 4) ----------------------------------------------------------
    onGet("/api/client/servers/{server_id}/subusers", ({ params }) => {
      const found = client(params.server_id, "server.subusers.read", false);
      if ("error" in found) return found.error;
      const data = (ctx.core().subusers[found.server.id] ?? [])
        .map(({ user_id: _user, ...subuser }) => subuser)
        .sort((a, b) => a.email.localeCompare(b.email));
      return json({ data });
    }),
    onPost("/api/client/servers/{server_id}/subusers", async ({ params, request }) => {
      const found = client(params.server_id, "server.subusers.create", true);
      if ("error" in found) return found.error;
      const body = await request.json();
      const email = body.email.trim().toLowerCase();
      const held = grantsOf(ctx, found.server);
      for (const [index, key] of body.permissions.entries()) {
        if (!SERVER_KEYS.includes(key as (typeof SERVER_KEYS)[number])) {
          return problem("validation_failed", {
            errors: [{ pointer: `/permissions/${index}`, code: "validation_failed" }],
          });
        }
        if (!held.includes(key)) {
          return problem("forbidden", {
            errors: [{ pointer: `/permissions/${index}`, code: "forbidden" }],
          });
        }
      }
      const core = ctx.core();
      const list = core.subusers[found.server.id] ?? [];
      if (list.length >= 50) return problem("subuser_limit_reached");
      let user = core.users.find((candidate) => candidate.email === email);
      if (user?.id === found.server.owner_id) {
        return problem("validation_failed", {
          errors: [{ pointer: "/email", code: "validation_failed" }],
        });
      }
      if (user !== undefined && list.some((sub) => sub.user_id === user?.id))
        return problem("conflict");
      if (user === undefined) {
        user = makeDirectoryUser({
          id: ctx.nextId("usr"),
          username: email.split("@")[0] ?? "user",
          email,
          setup_pending: true,
          created_at: ctx.now(),
        });
        core.users.push(user);
      }
      const subuser = {
        id: ctx.nextId("sub"),
        email,
        permissions: body.permissions,
        created_at: ctx.now(),
        updated_at: ctx.now(),
      };
      core.subusers[found.server.id] = [...list, { ...subuser, user_id: user.id }];
      ctx.save();
      return json(subuser, 201);
    }),
    onPatch(
      "/api/client/servers/{server_id}/subusers/{subuser_id}",
      async ({ params, request }) => {
        const found = client(params.server_id, "server.subusers.update", true);
        if ("error" in found) return found.error;
        const member = (ctx.core().subusers[found.server.id] ?? []).find(
          (sub) => sub.id === params.subuser_id,
        );
        if (member === undefined) return problem("not_found");
        if (member.user_id === ctx.user().id) return problem("forbidden");
        const { permissions: next } = await request.json();
        const held = grantsOf(ctx, found.server);
        const changed = [
          ...next.filter((key) => !member.permissions.includes(key)),
          ...member.permissions.filter((key) => !next.includes(key)),
        ];
        for (const key of changed) {
          if (!held.includes(key)) {
            const index = Math.max(0, next.indexOf(key));
            return problem("forbidden", {
              errors: [{ pointer: `/permissions/${index}`, code: "forbidden" }],
            });
          }
        }
        member.permissions = next;
        member.updated_at = ctx.now();
        ctx.save();
        const { user_id: _user, ...subuser } = member;
        return json(subuser);
      },
    ),
    onDelete("/api/client/servers/{server_id}/subusers/{subuser_id}", ({ params }) => {
      if (!ctx.signedIn()) return unauthorized();
      const server = reachable(ctx, params.server_id);
      if (server === undefined) return problem("not_found");
      if (server.suspended === true) return problem("server_suspended");
      const core = ctx.core();
      const list = core.subusers[server.id] ?? [];
      const member = list.find((sub) => sub.id === params.subuser_id);
      if (member === undefined) return problem("not_found");
      // D16: leaving needs no permission.
      if (
        member.user_id !== ctx.user().id &&
        !grantsOf(ctx, server).includes("server.subusers.delete")
      ) {
        return problem("forbidden");
      }
      core.subusers[server.id] = list.filter((sub) => sub !== member);
      ctx.save();
      return new Response(null, { status: 204 });
    }),

    // --- Startup and settings (D25, D27) ---------------------------------------------------
    onGet("/api/client/servers/{server_id}/startup", ({ params }) => {
      const found = client(params.server_id, "server.startup.read", false);
      if ("error" in found) return found.error;
      const server = found.server;
      const egg = ctx.eggs().find((candidate) => candidate.id === server.egg_id);
      const values = ctx.values()[server.id] ?? {};
      const definition = egg?.definition;
      const startup =
        definition?.startup.find((s) => s.label === server.startup_label) ?? definition?.startup[0];
      const custom = ctx.core().customImage[server.id] ?? null;
      return json({
        image_label: custom !== null ? null : (server.image_label ?? null),
        custom_image: custom !== null,
        images: (definition?.images ?? []).map((image) => ({ label: image.label })),
        startup_label: startup?.label ?? server.startup_label ?? "",
        startup_argv: startup?.argv ?? [],
        variables: (definition?.variables ?? [])
          .filter((variable) => variable.user_access !== "hidden")
          .map((variable) => ({
            env_name: variable.env_name,
            name: variable.name,
            description: variable.description,
            value: values[variable.env_name] ?? variable.default,
            user_access: variable.user_access === "write" ? ("write" as const) : ("read" as const),
            rules: variable.rules,
          })),
      });
    }),
    onPatch("/api/client/servers/{server_id}/startup", async ({ params, request }) => {
      const found = client(params.server_id, "server.startup.update", true);
      if ("error" in found) return found.error;
      const server = found.server;
      const body = await request.json();
      if (
        body.image_label !== undefined &&
        !grantsOf(ctx, server).includes("server.startup.image")
      ) {
        return problem("forbidden", { errors: [{ pointer: "/image_label", code: "forbidden" }] });
      }
      const egg = ctx.eggs().find((candidate) => candidate.id === server.egg_id);
      for (const [name, value] of Object.entries(body.variables ?? {})) {
        const variable = egg?.definition.variables.find((v) => v.env_name === name);
        if (variable === undefined || variable.user_access !== "write") {
          return problem("forbidden", {
            errors: [{ pointer: `/variables/${name}`, code: "forbidden" }],
          });
        }
        if (value.includes("invalid") || value.startsWith("-Xmx")) {
          return problem("validation_failed", {
            errors: [{ pointer: `/variables/${name}`, code: "validation_failed" }],
          });
        }
      }
      const values = ctx.values();
      values[server.id] = { ...(values[server.id] ?? {}), ...(body.variables ?? {}) };
      if (body.image_label !== undefined) server.image_label = body.image_label;
      bump(server);
      ctx.save();
      return json({ generation: server.generation ?? 1, image_label: server.image_label ?? null });
    }),
    onPatch("/api/client/servers/{server_id}/settings", async ({ params, request }) => {
      const found = client(params.server_id, "server.settings.rename", true);
      if ("error" in found) return found.error;
      const body = await request.json();
      if (body.name !== undefined && (body.name.trim() === "" || body.name.length > 64)) {
        return problem("validation_failed", {
          errors: [{ pointer: "/name", code: "validation_failed" }],
        });
      }
      if (body.name !== undefined) found.server.name = body.name;
      if (body.description !== undefined) found.server.description = body.description;
      ctx.save();
      return json({ name: found.server.name, description: found.server.description ?? "" });
    }),
    onPost("/api/client/servers/{server_id}/reinstall", ({ params }) => {
      const found = client(params.server_id, "server.settings.reinstall", true);
      if ("error" in found) return found.error;
      const server = found.server;
      if (!server.node_online) return problem("node_offline");
      if (server.provisioning !== "ready") return problem("server_not_ready");
      if (server.install_state === "pending" || server.install_state === "running") {
        return problem("server_installing");
      }
      return json({ command_id: ctx.queueInstall(server) }, 202);
    }),
  ];
}
