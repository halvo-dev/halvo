// MOCK BUILDS ONLY. TASK-0596: what a node with NodeLink v1.13 reports (load,
// swap, disks, addresses) and the runs of TASK-0581 and TASK-0582 (Docker disk
// usage, image prune, diagnostics bundle, daemon settings). Registered before the
// other node handlers: the node reads run them and complete their answer. The
// state lives in this module only and is gone after a reload. A run ends after a
// number of polls, never after a time.
//
// Values that make the mock node misbehave, for the states of the form:
// - time zone "Mars/Olympus": refused, the node does not know it
// - installation memory 16384: refused, more than the node has
// - console address with port 9999: the node loses its connection and takes the
//   change back; with port 9998 it comes back and the change is in force
// - log level "error" in force: the next removal of images stops midway
// The MTU of the server network (TASK-0675) waits while a server of the node runs.
import { getResponse, HttpHandler, type HttpResponse, type WebSocketHandler } from "msw";
import { parseAddresses } from "@/features/nodes/node-addresses-form";
import {
  type DaemonField,
  type DaemonRow,
  type DaemonUpdate,
  type DaemonValues,
  draftOf,
  isDaemonField,
  listenPort,
  parseDraft,
  reportedValue,
} from "@/features/nodes/node-daemon-model";
import type { Node, Schemas } from "@/lib/api";
import type { CoreOpsContext } from "@/mocks/core-ops";
import { json, onGet, onPatch, onPost, problem } from "@/mocks/http";

type Settings = Schemas["NodeDaemonSettings"];
type DiskRun = Schemas["NodeDockerDiskUsageRun"];
type PruneRun = Schemas["NodeImagePruneRun"];
type BundleRun = Schemas["NodeDiagnosticsRun"];

const GIB = 1024 ** 3;
const NONE: DaemonValues = {
  listen: null,
  sftp_listen: null,
  log_level: null,
  log_max_size_mib: null,
  log_max_file: null,
  installer_memory_mib: null,
  timezone: null,
  cpu_burst: null,
  disk_check_interval_seconds: null,
  search_skip: null,
  pull_timeout_seconds: null,
  pull_max_bytes: null,
  trusted_proxies: null,
  edge: null,
  extra_origins: null,
};
/** As the daemon writes them: a size and a time with the letter of their unit. */
const DEFAULTS: Record<DaemonField, string> = {
  listen: ":8443",
  sftp_listen: ":2022",
  log_level: "info",
  log_max_size_mib: "10m",
  log_max_file: "3",
  installer_memory_mib: "1024m",
  timezone: "Etc/UTC",
  cpu_burst: "true",
  disk_check_interval_seconds: "60s",
  search_skip: "node_modules,.git,cache,logs",
  pull_timeout_seconds: "3600s",
  pull_max_bytes: "10737418240",
  trusted_proxies: "",
  edge: "none",
  extra_origins: "",
};
const ROOT_FIELDS: readonly string[] = ["trusted_proxies", "edge", "extra_origins"];
/** The operator of the mock node set these in the env file. */
const LOCAL: Record<string, string> = { log_max_file: "5" };
const LOCAL_ROWS: DaemonRow[] = [
  ["data_dir", "/var/lib/halvo", "HALVOD_DATA_DIR"],
  ["tls_acme_challenge", "http-01", "HALVOD_TLS_ACME_CHALLENGE"],
  ["tls_acme_http_listen", ":80", "HALVOD_TLS_ACME_HTTP_LISTEN"],
].map(([name = "", value = "", key = ""]) => ({
  name,
  value,
  source: "env",
  scope: "local",
  locked: true,
  env_key: key,
}));

const TOO_OLD = "The node needs a newer daemon for this (NodeLink 1.13).";

const IMAGES = [
  "eclipse-temurin:17-jre",
  "ghcr.io/pelican-eggs/installers:alpine",
  "ghcr.io/pelican-eggs/yolks:java_17",
  "ghcr.io/pelican-eggs/yolks:java_8_mit_einem_sehr_langen_namen_fuer_die_vorschau_der_seite",
];

const DISKS: Schemas["NodeDisk"][] = [
  {
    mount_point: "/",
    total_bytes: 80 * GIB,
    used_bytes: 31 * GIB,
    purposes: ["root", "logs", "temp"],
  },
  {
    mount_point: "/srv/halvo",
    total_bytes: 500 * GIB,
    used_bytes: 90 * GIB,
    purposes: ["data", "archives"],
  },
  {
    mount_point: "/srv/sicherungen-der-kundenserver",
    total_bytes: 1000 * GIB,
    used_bytes: 880 * GIB,
    purposes: ["backups"],
  },
  {
    mount_point: "/var/lib/docker",
    total_bytes: 100 * GIB,
    used_bytes: 24 * GIB,
    purposes: ["docker"],
  },
];

interface NodeOps {
  /** Polls until the pending run or change ends. */
  polls: { disk: number; prune: number; bundle: number; settings: number };
  disk: DiskRun | null;
  prune: PruneRun | null;
  bundle: BundleRun | null;
  /** The last finished bundle: its download stays while a new one is made. */
  keptBundle: string | undefined;
  configured: DaemonValues;
  /** The values in force; a change replaces them once it is applied. */
  inForce: DaemonValues;
  status: Settings["status"];
  rejected: Settings["rejected_fields"];
  open: Settings["open_listeners"];
  /** The MTU the server network has (0: Docker's default). */
  mtu: number;
  /** The node is gone for this many reads of it. */
  gone: number;
  advertised: string[];
}

const now = () => new Date().toISOString();

function diskRun(images: number, at: string): DiskRun {
  return {
    state: "succeeded",
    error_type: null,
    created_at: at,
    finished_at: at,
    result: {
      containers_bytes: 1.4 * GIB,
      images_total: images,
      images_active: 5,
      images_bytes: (5 + (images - 5) * 0.9) * GIB,
      build_cache_bytes: 0.3 * GIB,
      measured_at: at,
    },
  };
}

function bundleText(run: Pick<BundleRun, "include_endpoints" | "include_logs" | "log_lines">) {
  const panel = run.include_endpoints ? "https://panel.example.com" : "[redacted]";
  const lines = [
    "Halvo diagnostics",
    "daemon: 0.1.0, NodeLink v1.13",
    "docker: 29.10.1, kernel: 7.0.0-48-generic",
    `panel: ${panel}`,
    "",
    "settings in force",
    "listen=:8443 trusted_proxies=[redacted]",
    "",
    "containers",
    "halvo-srv-01  running  ghcr.io/pelican-eggs/yolks:java_21",
  ];
  if (run.include_logs) lines.push("", "log", 'level=INFO msg="node connected" token=[redacted]');
  return `${lines.join("\n")}\n`;
}

function effectiveRows(values: DaemonValues): DaemonRow[] {
  const rows = (Object.keys(DEFAULTS) as DaemonField[]).map((name): DaemonRow => {
    const local = LOCAL[name];
    const value = values[name];
    const key = `HALVOD_${name.toUpperCase()}`;
    const scope = ROOT_FIELDS.includes(name) ? "root" : "panel";
    if (local !== undefined) {
      return { name, value: local, source: "env", scope, locked: true, env_key: key };
    }
    return {
      name,
      value: value === null ? DEFAULTS[name] : reportedValue(name, value),
      source: value === null ? "default" : "remote",
      scope,
      locked: false,
      env_key: key,
    };
  });
  return [...rows, ...LOCAL_ROWS];
}

function mtuRow(mtu: number): DaemonRow {
  return {
    name: "bridge_mtu",
    value: String(mtu),
    source: mtu === 0 ? "default" : "remote",
    scope: "panel",
    locked: false,
    env_key: null,
  };
}

export function createNodeOpsHandlers(
  ctx: CoreOpsContext,
  all: () => readonly (HttpHandler | WebSocketHandler)[],
  sudoActive: () => boolean,
): HttpHandler[] {
  const states = new Map<string, NodeOps>();
  const findNode = (id: string) => ctx.nodes().find((node) => node.id === id);
  /** Compare admin-nodes.ts: such a node is older than every new message. */
  const outdated = (node: Node) =>
    node.settings?.node_outdated === true || node.name.toLowerCase().includes("legacy");

  function opsOf(node: Node): NodeOps {
    let ops = states.get(node.id);
    if (ops === undefined) {
      ops = {
        polls: { disk: 0, prune: 0, bundle: 0, settings: 0 },
        disk:
          node.status === "online" && !outdated(node)
            ? diskRun(9, new Date(Date.now() - 86_400_000).toISOString())
            : null,
        prune: null,
        bundle: null,
        keptBundle: undefined,
        configured: NONE,
        inForce: NONE,
        status: "applied",
        rejected: [],
        open: [],
        mtu: node.settings?.bridge_mtu ?? 0,
        gone: 0,
        advertised: node.advertised_ips ?? [],
      };
      states.set(node.id, ops);
    }
    return ops;
  }

  function access(nodeId: string, permission: "admin.nodes.read" | "admin.nodes.manage") {
    if (!ctx.signedIn()) return { refusal: problem("unauthorized") };
    if (!ctx.user().root_admin && ctx.adminOn?.(permission, nodeId) !== true) {
      return { refusal: problem("forbidden") };
    }
    const node = findNode(nodeId);
    if (node === undefined) return { refusal: problem("not_found") };
    return { node, ops: opsOf(node) };
  }

  /** The checks of every request that needs the node itself. */
  function reachable(node: Node) {
    if (outdated(node)) return problem("feature_unavailable", { detail: TOO_OLD });
    if (node.status !== "online") return problem("node_offline");
    return undefined;
  }

  /** One poll of a pending run; true when it ends now. */
  function ends(ops: NodeOps, run: keyof NodeOps["polls"]): boolean {
    ops.polls[run] -= 1;
    return ops.polls[run] <= 0;
  }

  /** The answer of the handlers after these. */
  async function answer(request: Request): Promise<HttpResponse<never>> {
    const rest = all().filter(
      (handler): handler is HttpHandler => handler instanceof HttpHandler && !own.includes(handler),
    );
    const response = (await getResponse(rest, request)) ?? problem("not_found");
    return response as HttpResponse<never>;
  }

  function complete(body: Node, ops: NodeOps): Node {
    if (outdated(body) || body.status === "pending_enrollment") return body;
    return {
      ...body,
      ...(ops.gone > 0 ? { status: "offline" as const } : {}),
      interface_addresses: [
        { interface: "enp1s0", address: "203.0.113.5" },
        { interface: "enp1s0", address: "2001:db8::5" },
        { interface: "enp1s0", address: "203.0.113.6" },
        { interface: "wg0", address: "10.20.0.4" },
      ],
      advertised_ips: ops.advertised,
      swap_accounting: "supported",
    };
  }

  /** The node's answer to the last change. */
  function settle(ops: NodeOps) {
    const wanted = ops.configured;
    ops.rejected = [];
    if (wanted.timezone === "Mars/Olympus") {
      ops.rejected.push({ field: "timezone", code: "daemon_timezone_unknown" });
    }
    if (wanted.installer_memory_mib === 16_384) {
      ops.rejected.push({ field: "installer_memory_mib", code: "daemon_setting_out_of_range" });
    }
    if (ops.rejected.length > 0) {
      ops.status = "rejected";
      return;
    }
    if (listenPort(wanted.listen ?? "") === 9999) {
      ops.status = "rolled_back";
      return;
    }
    const previous = ops.inForce.listen ?? DEFAULTS.listen;
    if ((wanted.listen ?? DEFAULTS.listen) !== previous) {
      const closes = new Date(Date.now() + 600_000).toISOString();
      ops.open = [{ field: "listen", address: previous, closes_at: closes }];
    }
    ops.inForce = wanted;
    ops.status = "applied";
  }

  const own: HttpHandler[] = [
    onGet("/api/application/nodes/{node_id}", async ({ params, request }) => {
      const node = findNode(params.node_id);
      if (node === undefined) return undefined;
      const response = await answer(request);
      if (!response.ok) return response;
      const ops = opsOf(node);
      const body = complete((await response.json()) as Node, ops);
      if (ops.gone > 0) ops.gone -= 1;
      return json(body);
    }),

    onPatch("/api/application/nodes/{node_id}", async ({ params, request }) => {
      const node = ctx.user().root_admin ? findNode(params.node_id) : undefined;
      if (node === undefined) return undefined;
      const { advertised_ips: sent } = await request.clone().json();
      const ops = opsOf(node);
      if (sent !== undefined && sent !== null) {
        const { ips, problem: refusal } = parseAddresses(sent.join("\n"));
        if (refusal !== undefined) {
          const pointer = `/advertised_ips/${Math.max(0, sent.indexOf(refusal.value))}`;
          return problem("validation_failed", {
            errors: [{ pointer, code: "validation_failed" }],
          });
        }
        ops.advertised = ips;
      }
      const response = await answer(request);
      if (!response.ok) return response;
      return json(complete((await response.json()) as Node, ops));
    }),

    onGet("/api/application/nodes/{node_id}/stats", async ({ params, request }) => {
      const node = findNode(params.node_id);
      if (node === undefined || outdated(node)) return undefined;
      const response = await answer(request);
      if (!response.ok) return response;
      const body = (await response.json()) as Schemas["NodeStats"];
      if (body.samples.length === 0) return json(body);
      return json({
        ...body,
        samples: body.samples.map((sample) => ({
          ...sample,
          load_avg1_permille: 1240,
          load_avg5_permille: 980,
          load_avg15_permille: 800,
          swap_total_bytes: 8 * GIB,
          swap_used_bytes: 0.6 * GIB,
        })),
        disks: DISKS,
      });
    }),

    onGet("/api/application/nodes/{node_id}/docker/disk-usage", ({ params }) => {
      const { refusal, ops } = access(params.node_id, "admin.nodes.read");
      if (refusal !== undefined) return refusal;
      if (ops.disk === null) return problem("not_found");
      if (ops.disk.state === "pending" && ends(ops, "disk")) {
        const removed = ops.prune?.dry_run === false && ops.prune.state === "succeeded";
        ops.disk = { ...diskRun(removed ? 5 : 9, now()), created_at: ops.disk.created_at };
      }
      return json(ops.disk);
    }),
    onPost("/api/application/nodes/{node_id}/docker/disk-usage", ({ params }) => {
      const { refusal, node, ops } = access(params.node_id, "admin.nodes.manage");
      if (refusal !== undefined) return refusal;
      const refused = reachable(node);
      if (refused !== undefined) return refused;
      if (ops.disk?.state !== "pending") {
        ops.polls.disk = 1;
        ops.disk = {
          state: "pending",
          error_type: null,
          created_at: now(),
          finished_at: null,
          result: null,
        };
      }
      return json(ops.disk, 202);
    }),

    onGet("/api/application/nodes/{node_id}/docker/image-prune", ({ params }) => {
      const { refusal, ops } = access(params.node_id, "admin.nodes.read");
      if (refusal !== undefined) return refusal;
      if (ops.prune === null) return problem("not_found");
      if (ops.prune.state === "pending" && ends(ops, "prune")) {
        const stops = !ops.prune.dry_run && ops.inForce.log_level === "error";
        ops.prune = stops
          ? {
              ...ops.prune,
              state: "failed",
              error_type: "urn:halvo:problem:runtime_failed",
              finished_at: now(),
            }
          : {
              ...ops.prune,
              state: "succeeded",
              finished_at: now(),
              result: {
                dry_run: ops.prune.dry_run,
                images_removed: IMAGES.length,
                reclaimed_bytes: 3.6 * GIB,
                images: IMAGES,
              },
            };
      }
      return json(ops.prune);
    }),
    onPost("/api/application/nodes/{node_id}/docker/image-prune", async ({ params, request }) => {
      const { refusal, node, ops } = access(params.node_id, "admin.nodes.manage");
      if (refusal !== undefined) return refusal;
      const refused = reachable(node);
      if (refused !== undefined) return refused;
      const dryRun = (await request.json()).dry_run ?? false;
      if (ops.prune?.state === "pending") {
        return ops.prune.dry_run === dryRun ? json(ops.prune, 202) : problem("conflict");
      }
      ops.polls.prune = 1;
      ops.prune = {
        dry_run: dryRun,
        state: "pending",
        error_type: null,
        created_at: now(),
        finished_at: null,
        result: null,
      };
      return json(ops.prune, 202);
    }),

    onGet("/api/application/nodes/{node_id}/diagnostics", ({ params }) => {
      const { refusal, ops } = access(params.node_id, "admin.nodes.manage");
      if (refusal !== undefined) return refusal;
      if (ops.bundle === null) return problem("not_found");
      if (ops.bundle.state === "pending" && ends(ops, "bundle")) {
        const content = bundleText(ops.bundle);
        ops.keptBundle = content;
        ops.bundle = {
          ...ops.bundle,
          state: "succeeded",
          finished_at: now(),
          result: {
            content,
            bytes: new TextEncoder().encode(content).length,
            sha256: "0".repeat(64),
            redacted: [
              ...(ops.bundle.include_endpoints ? [] : ["panel_url", "node_addresses"]),
              "trusted_proxies",
              ...(ops.bundle.include_logs ? ["log_values"] : []),
            ],
          },
        };
      }
      return json(ops.bundle);
    }),
    onPost("/api/application/nodes/{node_id}/diagnostics", async ({ params, request }) => {
      const { refusal, node, ops } = access(params.node_id, "admin.nodes.manage");
      if (refusal !== undefined) return refusal;
      if (!sudoActive()) return problem("sudo_required");
      const refused = reachable(node);
      if (refused !== undefined) return refused;
      const body = await request.json();
      ops.polls.bundle = 1;
      ops.bundle = {
        include_endpoints: body.include_endpoints ?? false,
        include_logs: body.include_logs ?? true,
        log_lines: body.log_lines ?? 200,
        state: "pending",
        error_type: null,
        created_at: now(),
        finished_at: null,
        result: null,
      };
      return json(ops.bundle, 202);
    }),
    onGet("/api/application/nodes/{node_id}/diagnostics/download", ({ params }) => {
      const { refusal, ops } = access(params.node_id, "admin.nodes.manage");
      if (refusal !== undefined) return refusal;
      const content = ops.keptBundle;
      if (content === undefined) return problem("not_found");
      return new Response(content, {
        headers: {
          "Content-Type": "text/plain; charset=utf-8",
          "Content-Disposition": 'attachment; filename="halvo-node-diagnostics.txt"',
        },
      });
    }),

    onGet("/api/application/nodes/{node_id}/daemon-settings", ({ params }) => {
      const { refusal, node, ops } = access(params.node_id, "admin.nodes.read");
      if (refusal !== undefined) return refusal;
      if (ops.status === "pending" && ops.gone === 0 && ends(ops, "settings")) settle(ops);
      const inUse = ctx
        .servers()
        .some((server) => server.node_id === node.id && server.runtime_state !== "offline");
      if (node.status === "online" && !inUse) ops.mtu = node.settings?.bridge_mtu ?? 0;
      return json(settingsOf(node, ops));
    }),
    onPatch("/api/application/nodes/{node_id}/daemon-settings", async ({ params, request }) => {
      const { refusal, node, ops } = access(params.node_id, "admin.nodes.manage");
      if (refusal !== undefined) return refusal;
      if (outdated(node)) return problem("feature_unavailable", { detail: TOO_OLD });
      const body = (await request.json()) as DaemonUpdate;
      const names = Object.keys(body).filter(isDaemonField);
      if (names.some((name) => ROOT_FIELDS.includes(name))) {
        if (!ctx.user().root_admin) return problem("root_session_required");
        if (!sudoActive()) return problem("sudo_required");
      }
      const next = { ...ops.configured, ...body } as DaemonValues;
      const wrong = names.filter((name) => "problem" in parseDraft(name, draftOf(name, next)));
      if (wrong.length > 0) {
        return problem("validation_failed", {
          errors: wrong.map((name) => ({ pointer: `/${name}`, code: "validation_failed" })),
        });
      }
      const locked = names.filter((name) => LOCAL[name] !== undefined);
      if (locked.length > 0) {
        return problem("remote_settings_disabled", {
          errors: locked.map((name) => ({
            pointer: `/${name}`,
            code: "remote_settings_disabled",
          })),
        });
      }
      const port = listenPort(next.listen ?? "");
      const taken = ctx.core().allocations.some((a) => a.node_id === node.id && a.port === port);
      if (names.includes("listen") && taken) {
        return problem("daemon_port_in_use", {
          errors: [{ pointer: "/listen", code: "daemon_port_in_use" }],
        });
      }
      ops.configured = next;
      ops.status = "pending";
      ops.rejected = [];
      ops.polls.settings = 1;
      ops.gone = port === 9999 || port === 9998 ? 2 : 0;
      return json(settingsOf(node, ops));
    }),
  ];

  function settingsOf(node: Node, ops: NodeOps): Settings {
    return {
      configured: ops.configured,
      effective: outdated(node) ? null : [...effectiveRows(ops.inForce), mtuRow(ops.mtu)],
      status: ops.status,
      rejected_fields: ops.rejected,
      open_listeners: ops.open,
    };
  }
  return own;
}
