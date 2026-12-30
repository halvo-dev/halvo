// MOCK BUILDS ONLY. TASK-0597, TASK-0708: the lifecycle and network settings of
// a server and the export settings of a node as the panel treats them: a node
// before NodeLink v1.13 (its name contains "legacy") reports nothing about what
// its operator allows, and the panel refuses for it what it cannot apply.
// Registered before the handlers it completes: the server and node operations
// run the remaining handlers and complete their answer. The values last for the
// visit that `mock` in the address starts.
//
// `?mock=<scenario>&mock-lifecycle=on` adds an egg in shell mode and lets the
// first node allow the host network, two custom networks and mounts below
// /home/container; no other node allows any of it. `mock-lifecycle=old` makes
// every node one before v1.13.
import { getResponse, HttpHandler, type HttpResponse, type WebSocketHandler } from "msw";
import {
  BUILT_IN_CRASH,
  hasOwnAddress,
  type NetworkMode,
  type NodeCrashDefaults,
  networkModes,
} from "@/features/admin-servers/lifecycle-model";
import { isShellMode } from "@/features/eggs/shell-mode";
import { lineProblem } from "@/features/startup/shell-line";
import type { AdminServer, EggRecord, Node, NodeSettings, Schemas, Server } from "@/lib/api";
import { SHELL_LINE } from "@/mocks/admin-eggs-parity";
import type { CoreOpsContext } from "@/mocks/core-ops";
import { json, onGet, onPatch, onPost, problem, type SuccessBody } from "@/mocks/http";

type DetailsBody = SuccessBody<"/api/application/servers/{server_id}/details", "patch">;
type StartupBody = SuccessBody<"/api/application/servers/{server_id}/startup", "patch">;

/** What one server has of its own. */
interface Own {
  crash: Partial<NodeCrashDefaults>;
  autostart?: boolean;
  timezone?: string | null;
  startup_command?: string | null;
  skip_install?: boolean;
  network_name?: string | null;
}
interface NodeOwn {
  crash?: NodeCrashDefaults;
  network?: Schemas["NodeDefaultNetwork"];
  exports?: Pick<NodeSettings, "backup_export_max_bytes" | "backup_archive_digest">;
}

const FLAG = "halvo-mock-lifecycle";
const VALUES = "halvo-mock-lifecycle-values";
/**
 * Marks a request these handlers pass on. The handlers of the build limits
 * (admin-build-knobs.ts) also run all the others and would come back here.
 */
const PASSED_ON = "x-halvo-mock-lifecycle";
export const SHELL_EGG_ID = "egg_01jd0000000000000000000597";
const CRASH_FIELDS = Object.keys(BUILT_IN_CRASH) as (keyof NodeCrashDefaults)[];

/** The flag counts for the visit that `mock` starts, like the scenario itself. */
function seeded(): string | null {
  const params = new URLSearchParams(window.location.search);
  if (!params.has("mock")) return window.sessionStorage.getItem(FLAG);
  const flag = params.get("mock-lifecycle");
  if (flag === "on" || flag === "old") window.sessionStorage.setItem(FLAG, flag);
  else window.sessionStorage.removeItem(FLAG);
  return flag;
}

/** The values of this visit; `mock` in the address starts a new one. */
function storedValues(): { servers: Record<string, Own>; nodes: Record<string, NodeOwn> } {
  if (new URLSearchParams(window.location.search).has("mock")) {
    window.sessionStorage.removeItem(VALUES);
  }
  const stored = window.sessionStorage.getItem(VALUES);
  return stored === null ? { servers: {}, nodes: {} } : JSON.parse(stored);
}

function refused(pointer: string) {
  return problem("validation_failed", { errors: [{ pointer, code: "validation_failed" }] });
}

export function createServerLifecycleHandlers(
  ctx: CoreOpsContext,
  all: () => readonly (HttpHandler | WebSocketHandler)[],
): HttpHandler[] {
  const flag = seeded();
  const open = flag === "on";
  const beforeV113 = (node: Node) =>
    flag === "old" ||
    node.settings?.node_outdated === true ||
    node.name.toLowerCase().includes("legacy");
  const { servers, nodes } = storedValues();
  const save = () => window.sessionStorage.setItem(VALUES, JSON.stringify({ servers, nodes }));
  const root = () => ctx.signedIn() && ctx.user().root_admin;
  const findServer = (id: string) => ctx.servers().find((server) => server.id === id);
  function ownOf(id: string): Own {
    const stored = servers[id] ?? { crash: {} };
    servers[id] = stored;
    return stored;
  }

  const passedOn = (request: Request) => request.headers.has(PASSED_ON);
  /** The answer of the handlers after these. */
  async function answer(request: Request): Promise<HttpResponse<never>> {
    const rest = all().filter(
      (handler): handler is HttpHandler => handler instanceof HttpHandler && !own.includes(handler),
    );
    const headers = new Headers(request.headers);
    headers.set(PASSED_ON, "1");
    const passed = new Request(request, { headers });
    const response = (await getResponse(rest, passed)) ?? problem("not_found");
    // msw types the answer of a handler list without its body; it is the later handler's own.
    return response as HttpResponse<never>;
  }

  function seedEgg() {
    if (!open || ctx.eggs().some((egg) => egg.id === SHELL_EGG_ID)) return;
    const paper = ctx.eggs().find((egg) => egg.definition.variables.length > 0);
    if (paper === undefined) return;
    const { runtime: _runtime, ...definition } = structuredClone(paper.definition);
    const egg: EggRecord = {
      ...structuredClone(paper),
      id: SHELL_EGG_ID,
      server_count: 0,
      definition: {
        ...definition,
        name: "Paper (shell)",
        startup_mode: "shell",
        startup: [
          {
            label: "Default",
            argv: [
              SHELL_LINE.replace("{{var.LEVEL_NAME}}", "world").replace(
                " | tee",
                " --rcon {{var.RCON_PASSWORD}} --port {{server.container_port}} --gateway {{node.gateway_ipv4}} | tee",
              ),
            ],
          },
        ],
      },
    };
    ctx.eggs().push(egg);
  }

  function completeNode(node: Node): Node {
    const first = node.id === ctx.nodes()[0]?.id;
    // Neither has a node that never connected reported anything.
    const silent = beforeV113(node) || node.last_seen_at === null;
    const saved = nodes[node.id];
    return {
      ...node,
      docker_mode: node.docker_mode ?? (silent ? null : "root"),
      host_network_allowed: silent ? null : open && first,
      data_mount_targets_allowed: silent ? null : open && first,
      custom_networks: silent
        ? null
        : open && first
          ? [
              {
                name: "proxy-net",
                driver: "bridge",
                subnet: "172.30.0.0/24",
                gateway: "172.30.0.1",
                ip_range: null,
              },
              {
                name: "lan-ipvlan",
                driver: "ipvlan",
                subnet: "192.168.20.0/24",
                gateway: "192.168.20.1",
                ip_range: "192.168.20.128/26",
              },
            ]
          : [],
      reduced_isolation: ctx
        .servers()
        .some((server) => server.node_id === node.id && server.network_mode === "host"),
      ...(node.settings === undefined
        ? {}
        : {
            settings: {
              ...node.settings,
              crash_defaults: saved?.crash ?? BUILT_IN_CRASH,
              default_network: saved?.network ?? { mode: "bridge" },
              backup_archive_digest: "on_download",
              ...saved?.exports,
            },
          }),
    };
  }
  const nodeOf = (id: string | undefined): Node | undefined => {
    const node = ctx.nodes().find((candidate) => candidate.id === id);
    return node === undefined ? undefined : completeNode(node);
  };

  function crashOf(server: Server) {
    const { crash } = ownOf(server.id);
    const defaults = nodes[server.node_id]?.crash ?? BUILT_IN_CRASH;
    return {
      crash_policy: { ...defaults, ...crash },
      crash_policy_sources: {
        enabled: "enabled" in crash ? "server" : "node",
        clean_exit_is_crash: "clean_exit_is_crash" in crash ? "server" : "node",
        lock_seconds: "lock_seconds" in crash ? "server" : "node",
        excerpt_lines: "excerpt_lines" in crash ? "server" : "node",
      },
    } satisfies Partial<AdminServer>;
  }
  function detailsOf(server: Server) {
    const { autostart, timezone } = ownOf(server.id);
    return { ...crashOf(server), autostart: autostart ?? true, timezone: timezone ?? null };
  }
  function startupOf(server: Server) {
    const { startup_command, skip_install, network_name } = ownOf(server.id);
    return {
      startup_command: startup_command ?? null,
      skip_install: skip_install ?? false,
      network_name: server.network_mode === "custom" ? (network_name ?? null) : null,
    };
  }

  function storeCrash(id: string, overrides: Schemas["CrashPolicyOverrides"] | undefined) {
    if (overrides === undefined) return;
    const crash: Record<string, boolean | number> = { ...ownOf(id).crash };
    for (const field of CRASH_FIELDS) {
      const value = overrides[field];
      if (value === null) delete crash[field];
      else if (value !== undefined) crash[field] = value;
    }
    ownOf(id).crash = crash;
  }

  /** A setting only a node with NodeLink v1.13 applies. */
  function tooOld(
    node: Node | undefined,
    body: {
      crash_overrides?: Schemas["CrashPolicyOverrides"] | undefined;
      autostart?: boolean | undefined;
      timezone?: string | null | undefined;
    },
  ): boolean {
    return (
      node?.host_network_allowed === null &&
      ((body.crash_overrides?.lock_seconds ?? BUILT_IN_CRASH.lock_seconds) !==
        BUILT_IN_CRASH.lock_seconds ||
        (body.crash_overrides?.excerpt_lines ?? BUILT_IN_CRASH.excerpt_lines) !==
          BUILT_IN_CRASH.excerpt_lines ||
        body.autostart === false ||
        body.timezone != null)
    );
  }

  function modeRefusal(node: Node | undefined, mode: NetworkMode, name: string | undefined) {
    const { offered } = networkModes({ node, mayAllocate: true });
    if (mode === "macvlan") return undefined; // the later handler answers
    if (!offered.includes(mode)) {
      return problem("network_mode_unavailable", {
        errors: [{ pointer: "/network_mode", code: "network_mode_unavailable" }],
      });
    }
    const known = node?.custom_networks?.some((network) => network.name === name) === true;
    return mode === "custom" && !known ? refused("/network_name") : undefined;
  }

  function lineRefusal(eggId: string | undefined, line: string | null | undefined) {
    if (line === undefined || line === null) return undefined;
    const definition = ctx.eggs().find((egg) => egg.id === eggId)?.definition;
    const declared = definition?.variables.map((variable) => variable.env_name) ?? [];
    return definition === undefined ||
      !isShellMode(definition) ||
      lineProblem(line, declared) !== undefined
      ? refused("/startup_command")
      : undefined;
  }

  const own: HttpHandler[] = [
    onGet("/api/application/eggs", () => {
      seedEgg();
      return undefined;
    }),
    onGet("/api/application/eggs/{egg_id}", () => {
      seedEgg();
      return undefined;
    }),

    onGet("/api/application/nodes", async ({ request }) => {
      if (passedOn(request)) return undefined;
      const response = await answer(request);
      if (!response.ok) return response;
      const body = (await response.json()) as SuccessBody<"/api/application/nodes", "get">;
      return json({ ...body, data: body.data.map(completeNode) });
    }),
    onGet("/api/application/nodes/{node_id}", async ({ request }) => {
      if (passedOn(request)) return undefined;
      const response = await answer(request);
      return response.ok ? json(completeNode((await response.json()) as Node)) : response;
    }),
    onPatch("/api/application/nodes/{node_id}", async ({ params, request }) => {
      const node = !passedOn(request) && root() ? nodeOf(params.node_id) : undefined;
      if (node === undefined) return undefined;
      const {
        crash_defaults: crash,
        default_network: network,
        backup_export_max_bytes: space,
        backup_archive_digest: digest,
        ...rest
      } = await request.clone().json();
      if ([crash, network, space, digest].every((value) => value == null)) {
        const response = await answer(request);
        return response.ok ? json(completeNode((await response.json()) as Node)) : response;
      }
      if (network != null) {
        const refusal = modeRefusal(node, network.mode, network.network_name);
        if (refusal !== undefined) return refusal;
        if (network.mode === "macvlan" && node.settings?.macvlan == null) {
          return problem("macvlan_unavailable");
        }
      }
      if (
        node.host_network_allowed === null &&
        crash != null &&
        (crash.lock_seconds !== BUILT_IN_CRASH.lock_seconds ||
          crash.excerpt_lines !== BUILT_IN_CRASH.excerpt_lines)
      ) {
        return problem("feature_unavailable", { detail: "node_outdated" });
      }
      if (space != null && space < 0) return refused("/backup_export_max_bytes");
      if (node.host_network_allowed === null && (space != null || digest === "after_backup")) {
        return problem("feature_unavailable", { detail: "node_outdated" });
      }
      nodes[node.id] = {
        ...nodes[node.id],
        ...(crash != null ? { crash } : {}),
        ...(network != null ? { network } : {}),
        exports: {
          ...nodes[node.id]?.exports,
          ...(space != null ? { backup_export_max_bytes: space } : {}),
          ...(digest != null ? { backup_archive_digest: digest } : {}),
        },
      };
      save();
      if (Object.keys(rest).length === 0) return json(completeNode(node));
      const response = await answer(new Request(request, { body: JSON.stringify(rest) }));
      return response.ok ? json(completeNode((await response.json()) as Node)) : response;
    }),

    onGet("/api/application/servers/{server_id}", async ({ params, request }) => {
      if (passedOn(request)) return undefined;
      const server = findServer(params.server_id);
      const response = await answer(request);
      if (server === undefined || !response.ok) return response;
      const body = (await response.json()) as AdminServer;
      return json({ ...body, ...detailsOf(server), ...startupOf(server) });
    }),
    onPatch("/api/application/servers/{server_id}/details", async ({ params, request }) => {
      const server = !passedOn(request) && root() ? findServer(params.server_id) : undefined;
      if (server === undefined) return undefined;
      const { crash_overrides, autostart, timezone, ...rest } = await request.clone().json();
      if (tooOld(nodeOf(server.node_id), { crash_overrides, autostart, timezone })) {
        return problem("feature_unavailable", { detail: "node_outdated" });
      }
      const response = await answer(new Request(request, { body: JSON.stringify(rest) }));
      if (!response.ok) return response;
      storeCrash(server.id, crash_overrides);
      if (autostart !== undefined) ownOf(server.id).autostart = autostart;
      if (timezone !== undefined) ownOf(server.id).timezone = timezone;
      save();
      return json({ ...((await response.json()) as DetailsBody), ...detailsOf(server) });
    }),
    onPatch("/api/application/servers/{server_id}/startup", async ({ params, request }) => {
      const server = !passedOn(request) && root() ? findServer(params.server_id) : undefined;
      if (server === undefined) return undefined;
      const body = await request.clone().json();
      const { startup_command: line, skip_install: skip, network_name: name, ...rest } = body;
      const node = nodeOf(server.node_id);
      const mode = body.network_mode ?? server.network_mode ?? "bridge";
      const refusal =
        lineRefusal(body.egg_id ?? server.egg_id, line) ??
        (body.network_mode !== undefined || name !== undefined
          ? modeRefusal(node, mode, name)
          : undefined);
      if (refusal !== undefined) return refusal;
      if ((mode === "host" || mode === "custom") && ctx.core().forceOutgoing[server.id] === true) {
        return refused("/force_outgoing_ip");
      }
      const eggChanged = body.egg_id !== undefined && body.egg_id !== server.egg_id;
      const response = await answer(new Request(request, { body: JSON.stringify(rest) }));
      if (!response.ok) return response;
      const stored = ownOf(server.id);
      if (line !== undefined) stored.startup_command = line;
      else if (eggChanged) stored.startup_command = null;
      if (skip !== undefined) stored.skip_install = skip;
      if (name !== undefined) stored.network_name = name;
      save();
      return json({ ...((await response.json()) as StartupBody), ...startupOf(server) });
    }),

    onPost("/api/application/servers", async ({ request }) => {
      if (passedOn(request) || !root()) return undefined;
      const body = await request.clone().json();
      const node = nodeOf(body.node_id);
      const refusal =
        lineRefusal(body.egg_id, body.startup_command) ??
        (body.network_mode !== undefined && body.deploy === undefined
          ? modeRefusal(node, body.network_mode, body.network_name)
          : undefined);
      if (refusal !== undefined) return refusal;
      if (body.deploy?.port_range !== undefined && body.deploy.port_ranges !== undefined) {
        return refused("/deploy/port_ranges");
      }
      if (tooOld(node, body)) return problem("feature_unavailable", { detail: "node_outdated" });
      const mode = body.network_mode ?? node?.settings?.default_network?.mode;
      const name = body.network_name ?? node?.settings?.default_network?.network_name;
      if (mode === "macvlan" && node !== undefined && node.settings?.macvlan == null) {
        return problem("macvlan_unavailable");
      }
      if (
        mode !== undefined &&
        hasOwnAddress(mode, name, node?.custom_networks) &&
        body.allocations !== undefined
      ) {
        return refused("/allocations");
      }
      const response = await answer(request);
      if (!response.ok) return response;
      const created = (await response.json()) as Server;
      const server = findServer(created.id);
      if (server === undefined) return json(created, 201);
      if (mode !== undefined) server.network_mode = mode;
      if (body.description !== undefined) server.description = body.description;
      storeCrash(server.id, body.crash_overrides);
      const stored = ownOf(server.id);
      if (body.autostart !== undefined) stored.autostart = body.autostart;
      if (body.timezone !== undefined) stored.timezone = body.timezone;
      if (body.startup_command !== undefined) stored.startup_command = body.startup_command;
      if (body.skip_install !== undefined) stored.skip_install = body.skip_install;
      if (name !== undefined) stored.network_name = name;
      ctx.save();
      save();
      return json({ ...created, ...(mode !== undefined ? { network_mode: mode } : {}) }, 201);
    }),
  ];
  return own;
}
