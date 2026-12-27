// The SPEC-0010 part of the MSW-backed preview (TASK-0095): admin roles,
// admin user management, health checks and the monitoring token, panel logs,
// the dashboards and the branding files. Typed from the generated client like
// panel.ts; it follows the frozen contract closely enough to drive every
// state of the UI, not to replace the panel's own tests.
//
// `?mock=servers` has three roles, a suspended and a protected user (every
// change of that user answers target_not_dominated, D25/D52), mixed health
// results, three log days (today with 1 200 lines, among them a hostile one)
// and a logo. `empty` and `fresh` have nothing of that; `loading` never
// answers the admin reads, `error` fails them; a non-root session gets 403.
// The user export (TASK-0490) answers in the contract's order: sudo, grant,
// the actor's export budget (shared with the own export, panel.ts), not_found,
// dominance by the D25/D52 rule (role grants and server access); `users-export`
// is a role holder without admin.activity.ips, who gets the IP fields redacted.
import { type Permission, permissions } from "@halvo/permissions";
import { delay, type HttpHandler, HttpResponse, http } from "msw";
import type { Schemas } from "@/lib/api";
import { type CoreOpsContext, grantsOf } from "@/mocks/core-ops";
import { json, onDelete, onGet, onPatch, onPost, onPut, problem } from "@/mocks/http";

type Role = Schemas["Role"];
type AdminUser = Schemas["AdminUser"];
type HealthReport = Schemas["HealthReport"];
type HealthCheck = Schemas["HealthCheck"];
type LogDay = Schemas["PanelLogDay"];
type Asset = Schemas["BrandingAssetName"];

interface Account {
  email_verified: boolean;
  suspended_at: string | null;
  has_password: boolean;
  mfa_enabled: boolean;
  role_ids: string[];
  /** Holds rights the mock's admin lacks: every change answers target_not_dominated. */
  protected?: boolean;
}

interface AdminMockState {
  scenario: string;
  roles: Role[];
  accounts: Record<string, Account>;
  health: HealthReport;
  /** The last refresh per actor (ms), for the per-actor limit of D10. */
  refreshedBy: Record<string, number>;
  logDays: LogDay[];
  branding: Record<Asset, boolean>;
  hasToken: boolean;
}

const STORAGE_KEY = "halvo.mock-admin";
const NODE_1 = "node_01jd0000000000000000000001";
const NODE_2 = "node_01jd0000000000000000000002";
const ADMIN_ID = "usr_01jd0000000000000000000001";
const PLAYER_ID = "usr_01jd0000000000000000000002";
const MOD_ID = "usr_01jd0000000000000000000005";
const SUSPENDED_ID = "usr_01jd0000000000000000000007";
const PROTECTED_ID = "usr_01jd0000000000000000000008";
const LINES_TODAY = 1200;
const HOSTILE_LINE =
  '{"time":"2026-11-25T08:00:03Z","level":"WARN","msg":"<img src=x onerror=alert(1)> rejected","path":"/api/client/servers"}';
/** A 1 × 1 PNG (the mock's stored logo). */
export const TINY_PNG =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==";

function today(): string {
  return new Date().toISOString().slice(0, 10);
}

function daysAgo(days: number): string {
  return new Date(Date.now() - days * 86_400_000).toISOString().slice(0, 10);
}

function check(
  id: HealthCheck["id"],
  status: HealthCheck["status"],
  state: string,
  details: HealthCheck["details"] = [],
): HealthCheck {
  return {
    id,
    status,
    message_key: `health.${id}.${state}`,
    details,
    checked_at: new Date().toISOString(),
  };
}

function summarize(checks: HealthCheck[], refreshedAt: string | null): HealthReport {
  const failed = checks.filter((entry) => entry.status === "failed").length;
  const warnings = checks.filter((entry) => entry.status === "warning").length;
  return {
    status: failed > 0 ? "failed" : warnings > 0 ? "warning" : "ok",
    stale: false,
    refreshed_at: refreshedAt,
    failed_count: failed,
    warning_count: warnings,
    checks,
  };
}

// The detail names and values the panel sends (internal/panel/admin/health/checks.go):
// counts, sizes and versions only, never node names (S-13).
function filledChecks(): HealthCheck[] {
  return [
    check("database", "ok", "ok", [{ name: "latency_ms", value: "3" }]),
    check("job_queue", "warning", "backlog", [
      { name: "stuck", value: "0" },
      { name: "retryable", value: "42" },
    ]),
    check("scheduler", "ok", "ok", [{ name: "last_run_age_s", value: "31" }]),
    check("disk_space", "ok", "ok", [
      { name: "data.free_bytes", value: "48318382080" },
      { name: "data.free_percent", value: "38" },
      { name: "log.free_bytes", value: "21474836480" },
      { name: "log.free_percent", value: "61" },
    ]),
    check("panel_version", "ok", "ok", [
      { name: "version", value: "1.0.0-dev+mock" },
      { name: "contract", value: "1" },
    ]),
    check("daemons", "failed", "offline", [
      { name: "nodes", value: "3" },
      { name: "offline", value: "1" },
      { name: "outdated", value: "0" },
    ]),
    check("debug_mode", "ok", "ok"),
    check("mail", "ok", "ok"),
    check("recovery_key", "ok", "ok", [{ name: "repositories_without_recovery", value: "0" }]),
    check("backup_gateway", "ok", "ok", [
      { name: "targets", value: "2" },
      { name: "unreachable", value: "0" },
    ]),
    check("suspicious_backups", "ok", "ok", [
      { name: "unreviewed", value: "0" },
      { name: "integrity_refused", value: "0" },
    ]),
    check("admins_without_mfa", "warning", "found", [{ name: "admins", value: "1" }]),
  ];
}

function role(overrides: Partial<Role> & Pick<Role, "id" | "name" | "permissions">): Role {
  return {
    description: "",
    nodes: { all: true, node_ids: [] },
    user_count: 0,
    created_at: "2026-11-24T10:00:00Z",
    ...overrides,
  };
}

function initialAdmin(scenario: string): AdminMockState {
  const filled =
    scenario === "servers" || scenario === "settings-admin" || scenario === "users-export";
  const accounts: Record<string, Account> = {
    [ADMIN_ID]: {
      email_verified: true,
      suspended_at: null,
      has_password: true,
      mfa_enabled: filled,
      role_ids: [],
    },
    [PLAYER_ID]: {
      email_verified: true,
      suspended_at: null,
      has_password: true,
      mfa_enabled: false,
      role_ids: filled ? ["rol_01jd0000000000000000000001"] : [],
    },
    [MOD_ID]: {
      email_verified: false,
      suspended_at: null,
      has_password: false,
      mfa_enabled: false,
      role_ids: [],
    },
  };
  if (filled) {
    accounts[SUSPENDED_ID] = {
      email_verified: true,
      suspended_at: "2026-11-24T18:30:00Z",
      has_password: true,
      mfa_enabled: true,
      role_ids: [],
    };
    accounts[PROTECTED_ID] = {
      email_verified: true,
      suspended_at: null,
      has_password: true,
      mfa_enabled: true,
      role_ids: ["rol_01jd0000000000000000000002"],
      protected: true,
    };
  }
  return {
    scenario,
    roles: filled
      ? [
          role({
            id: "rol_01jd0000000000000000000001",
            name: "Support",
            description: "Sees users and servers, reads the health checks.",
            permissions: ["admin.health.read", "admin.servers.read", "admin.users.read"],
          }),
          role({
            id: "rol_01jd0000000000000000000002",
            name: "Frankfurt operators",
            permissions: ["admin.nodes.manage", "admin.servers.details", "admin.servers.suspend"],
            nodes: { all: false, node_ids: [NODE_1] },
          }),
          role({
            id: "rol_01jd0000000000000000000003",
            name: "Betreuung-der-Weltenbummler-Netzwerkknoten-im-Rechenzentrum-Nord",
            description:
              "Darf Server auf dem Erweiterungsknoten neu installieren und Sicherungen verwalten.",
            permissions: ["admin.backups.manage", "admin.servers.reinstall"],
            nodes: { all: false, node_ids: [NODE_2] },
          }),
        ]
      : [],
    accounts,
    health: filled ? summarize(filledChecks(), new Date().toISOString()) : summarize([], null),
    refreshedBy: {},
    logDays: filled
      ? [
          { date: today(), size_bytes: 412_301, parts: 1 },
          { date: daysAgo(1), size_bytes: 1_073_741_824 + 52_000, parts: 2 },
          { date: daysAgo(2), size_bytes: 8_192, parts: 1 },
        ]
      : [],
    branding: { logo: filled, favicon: false },
    hasToken: filled,
  };
}

function load(): AdminMockState {
  const scenario = new URLSearchParams(window.location.search).get("mock");
  if (scenario !== null) return initialAdmin(scenario);
  try {
    const stored = window.sessionStorage.getItem(STORAGE_KEY);
    if (stored !== null) return JSON.parse(stored) as AdminMockState;
  } catch {
    // Fall through to the default.
  }
  return initialAdmin("fresh");
}

const LEVELS = ["DEBUG", "INFO", "INFO", "WARN", "INFO", "ERROR", "DEBUG", "INFO"] as const;
const LEVEL_RANK: Record<string, number> = { DEBUG: 0, INFO: 1, WARN: 2, ERROR: 3 };

/** The deterministic lines of a mock log day. */
function linesOf(day: LogDay, index: number): string[] {
  const count = index === 0 ? LINES_TODAY : index === 1 ? 40 : 3;
  const lines: string[] = [];
  for (let n = 0; n < count; n += 1) {
    if (index === 0 && n === 2) {
      lines.push(HOSTILE_LINE);
      continue;
    }
    const level = LEVELS[n % LEVELS.length] ?? "INFO";
    const seconds = String(n % 60).padStart(2, "0");
    const minutes = String(Math.floor(n / 60) % 60).padStart(2, "0");
    const record: Record<string, string | number | boolean> = {
      time: `${day.date}T08:${minutes}:${seconds}Z`,
      level,
      msg: level === "ERROR" ? "node request failed" : "request served",
      method: "GET",
      path: `/api/client/servers/srv_01jd0000000000000000000001/resources?line=${n}`,
      status: level === "ERROR" ? 502 : 200,
      duration_ms: (n * 7) % 230,
      client_ip: "203.0.113.24",
    };
    if (n === 5) {
      record.msg = `long record ${"x".repeat(600)}`;
      record.truncated = true;
    }
    if (index === 0 && n === 7) {
      // D34: a record at the 64 KiB bound (shown clipped, whole in a dialog).
      record.msg = `huge record ${"y".repeat(65_000)}`;
      record.truncated = true;
    }
    if (index === 0 && n === 9) {
      // A right-to-left override in a value (slog does not escape it): shown visibly.
      record.client_ip = "\u202E42.0.113.302\u202C";
    }
    lines.push(JSON.stringify(record));
  }
  return lines;
}

export function decodeBase64(text: string): Uint8Array {
  return Uint8Array.from(atob(text), (char) => char.charCodeAt(0));
}

export function createAdminMock(
  ctx: CoreOpsContext,
  deps: {
    sudoActive: () => boolean;
    mailConfigured: () => boolean;
    hasBackupTarget: () => boolean;
    /** The session's admin grants (root: all; a mock role holder: its set). */
    can: (permission: Permission) => boolean;
    /** TASK-0490: spends one attempt of the caller's export budget; a 429 once it is used. */
    spendExport: () => Response | undefined;
  },
): HttpHandler[] {
  const state = load();
  const save = () => {
    try {
      window.sessionStorage.setItem(STORAGE_KEY, JSON.stringify(state));
    } catch {
      // Mock state is best effort.
    }
  };
  save();
  // Uploaded image bytes stay in memory only (never in session storage).
  const images: Partial<Record<Asset, Uint8Array>> = {};
  if (state.branding.logo) images.logo = decodeBase64(TINY_PNG);

  const isRoot = () => ctx.signedIn() && ctx.user().root_admin;
  /** The outcome of an admin request: undefined when it may go on (the panel's authz.Check). */
  function gate(permission: Permission, read = true) {
    if (!ctx.signedIn()) return problem("unauthorized");
    if (!deps.can(permission)) return problem("forbidden");
    if (read && state.scenario === "error") return problem("internal");
    return undefined;
  }
  /** The dashboard: any admin grant (D31: forbidden without one). */
  function gateAny() {
    if (!ctx.signedIn()) return problem("unauthorized");
    if (
      !ctx.user().root_admin &&
      !Object.keys(permissions).some(
        (key) => key.startsWith("admin.") && deps.can(key as Permission),
      )
    ) {
      return problem("forbidden");
    }
    if (state.scenario === "error") return problem("internal");
    return undefined;
  }
  const hang = () => state.scenario === "loading";

  function account(id: string): Account {
    const existing = state.accounts[id];
    if (existing !== undefined) return existing;
    const created: Account = {
      email_verified: true,
      suspended_at: null,
      has_password: true,
      mfa_enabled: false,
      role_ids: [],
    };
    state.accounts[id] = created;
    return created;
  }

  function roleRefs(ids: readonly string[]) {
    return ids
      .map((id) => state.roles.find((candidate) => candidate.id === id))
      .filter((found): found is Role => found !== undefined)
      .map((found) => ({ id: found.id, name: found.name }));
  }

  function withCounts(found: Role): Role {
    const holders = Object.values(state.accounts).filter((entry) =>
      entry.role_ids.includes(found.id),
    ).length;
    return { ...found, user_count: holders };
  }

  function adminUser(id: string): AdminUser | undefined {
    const entry = ctx.core().users.find((candidate) => candidate.id === id);
    if (entry === undefined) return undefined;
    const extra = account(id);
    return {
      id: entry.id,
      username: entry.username,
      email: entry.email,
      email_verified: extra.email_verified,
      root_admin: entry.root_admin,
      suspended: extra.suspended_at !== null,
      suspended_at: extra.suspended_at,
      setup_pending: entry.setup_pending,
      has_password: extra.has_password,
      mfa_enabled: extra.mfa_enabled,
      roles: roleRefs(extra.role_ids),
      created_at: entry.created_at,
    };
  }

  function activeRoots(): string[] {
    return ctx
      .core()
      .users.filter((entry) => entry.root_admin && account(entry.id).suspended_at === null)
      .map((entry) => entry.id);
  }

  /**
   * D25, D52 for the export (deleteAdminUser's rule): a root target needs a
   * root actor; otherwise the actor holds every admin key of the target's
   * roles (implications included) and admin.servers.read and
   * admin.servers.delete wherever the target owns a server or is a subuser.
   * The mock's role holders hold their keys on every node.
   */
  function dominates(id: string): boolean {
    const entry = ctx.core().users.find((candidate) => candidate.id === id);
    if (entry === undefined) return false;
    if (entry.root_admin) return isRoot();
    if (isRoot()) return true;
    const keys = new Set<Permission>();
    const queue = state.roles
      .filter((found) => account(id).role_ids.includes(found.id))
      .flatMap((found) => found.permissions)
      .filter((key): key is Permission => Object.hasOwn(permissions, key));
    while (queue.length > 0) {
      const key = queue.pop() as Permission;
      if (keys.has(key)) continue;
      keys.add(key);
      queue.push(...permissions[key].implies);
    }
    if ([...keys].some((key) => permissions[key].scope === "admin" && !deps.can(key))) {
      return false;
    }
    const serverAccess = ctx
      .servers()
      .some(
        (server) =>
          server.owner_id === id ||
          (ctx.core().subusers[server.id] ?? []).some((sub) => sub.user_id === id),
      );
    return !serverAccess || (deps.can("admin.servers.read") && deps.can("admin.servers.delete"));
  }

  /** The common refusals of a change of another account (D25, D26, D52). */
  function targetRefusal(id: string) {
    const entry = ctx.core().users.find((candidate) => candidate.id === id);
    if (entry === undefined) return problem("not_found");
    if (account(id).protected === true) return problem("target_not_dominated");
    return undefined;
  }

  function validRolePermissions(keys: readonly string[]): boolean {
    return keys.every(
      (key) =>
        Object.hasOwn(permissions, key) &&
        permissions[key as Permission].scope === "admin" &&
        permissions[key as Permission].grantableTo.includes("admin_role"),
    );
  }

  function roleScopeError(keys: readonly string[], nodes: Role["nodes"] | undefined) {
    if (nodes === undefined || nodes.all) return undefined;
    if (nodes.node_ids.length === 0 || nodes.node_ids.length > 256) {
      return problem("validation_failed", {
        errors: [{ pointer: "/nodes/node_ids", code: "validation_failed" }],
      });
    }
    if (keys.some((key) => !permissions[key as Permission].nodeScoped)) {
      return problem("validation_failed", {
        errors: [{ pointer: "/nodes", code: "validation_failed" }],
      });
    }
    return undefined;
  }

  function dashboard(): Schemas["AdminDashboard"] {
    const can = deps.can;
    const servers = ctx.servers();
    const count = (predicate: (server: (typeof servers)[number]) => boolean) =>
      servers.filter(predicate).length;
    const users = ctx.core().users;
    const adminsWithoutMfa = users.filter(
      (entry) =>
        (entry.root_admin || account(entry.id).role_ids.length > 0) &&
        !account(entry.id).mfa_enabled,
    ).length;
    const full: Schemas["AdminDashboard"] = {
      panel_version: "1.0.0-dev+mock",
      help_links: [
        { label_key: "dashboard.help.documentation", url: "https://halvo.example.org/docs" },
        { label_key: "dashboard.help.community", url: "https://halvo.example.org/community" },
        { label_key: "dashboard.help.unknown_key", url: "https://status.example.org/halvo" },
      ],
      nodes: {
        online: ctx.nodes().filter((node) => node.status === "online").length,
        total: ctx.nodes().length,
      },
      servers: {
        total: servers.length,
        running: count((server) => server.runtime_state === "running" && !server.suspended),
        starting: count((server) => server.runtime_state === "starting"),
        stopping: count((server) => server.runtime_state === "stopping"),
        offline: count((server) => server.runtime_state === "offline" && !server.suspended),
        unknown: count(
          (server) => server.runtime_state === "unknown" && server.provisioning === "ready",
        ),
        installing: count((server) => server.provisioning !== "ready"),
        suspended: count((server) => server.suspended === true),
      },
      users: {
        total: users.length,
        suspended: users.filter((entry) => account(entry.id).suspended_at !== null).length,
      },
      admins_without_mfa: adminsWithoutMfa,
      health: {
        status: state.health.status,
        failed_count: state.health.failed_count,
        stale: state.health.stale,
      },
      onboarding_nodes: ctx.nodes().length === 0,
      onboarding_eggs: ctx.eggs().length === 0,
      onboarding_backup_target: !deps.hasBackupTarget(),
      onboarding_mail: !deps.mailConfigured(),
    };
    // D31: a widget the caller may not see is absent, not zeroed.
    const widgets: [keyof Schemas["AdminDashboard"], boolean][] = [
      ["nodes", can("admin.nodes.read")],
      ["servers", can("admin.servers.read")],
      ["users", can("admin.users.read")],
      ["admins_without_mfa", can("admin.users.read")],
      ["health", can("admin.health.read")],
      ["onboarding_nodes", can("admin.nodes.manage")],
      ["onboarding_eggs", can("admin.eggs.manage")],
      ["onboarding_backup_target", can("admin.settings.read")],
      ["onboarding_mail", can("admin.settings.read")],
    ];
    for (const [key, allowed] of widgets) if (!allowed) delete full[key];
    return full;
  }

  return [
    // --- Roles (D1, D5, D6) -------------------------------------------------------------
    onGet("/api/application/roles", async () => {
      const refused = gate("admin.roles.read");
      if (refused !== undefined) return refused;
      if (hang()) await delay("infinite");
      const data = state.roles.toSorted((a, b) => a.name.localeCompare(b.name)).map(withCounts);
      return json({ data, next_cursor: null });
    }),
    onGet("/api/application/roles/{role_id}", async ({ params }) => {
      const refused = gate("admin.roles.read");
      if (refused !== undefined) return refused;
      if (hang()) await delay("infinite");
      const found = state.roles.find((candidate) => candidate.id === params.role_id);
      return found === undefined ? problem("not_found") : json(withCounts(found));
    }),
    onPost("/api/application/roles", async ({ request }) => {
      const refused = gate("admin.roles.manage", false);
      if (refused !== undefined) return refused;
      const body = await request.json();
      const name = body.name.trim();
      if (name === "" || [...name].length > 64) {
        return problem("validation_failed", {
          errors: [{ pointer: "/name", code: "validation_failed" }],
        });
      }
      if (!validRolePermissions(body.permissions) || body.permissions.length === 0) {
        return problem("validation_failed", {
          errors: [{ pointer: "/permissions", code: "validation_failed" }],
        });
      }
      const scopeError = roleScopeError(body.permissions, body.nodes);
      if (scopeError !== undefined) return scopeError;
      if (state.roles.some((candidate) => candidate.name === name)) return problem("conflict");
      if (state.roles.length >= 100) return problem("role_limit_reached");
      const created = role({
        id: ctx.nextId("rol"),
        name,
        description: body.description ?? "",
        permissions: body.permissions.toSorted(),
        nodes: body.nodes ?? { all: true, node_ids: [] },
        created_at: ctx.now(),
      });
      state.roles.push(created);
      save();
      return json(withCounts(created), 201);
    }),
    onPatch("/api/application/roles/{role_id}", async ({ params, request }) => {
      const refused = gate("admin.roles.manage", false);
      if (refused !== undefined) return refused;
      const found = state.roles.find((candidate) => candidate.id === params.role_id);
      if (found === undefined) return problem("not_found");
      const body = await request.json();
      const permissionsNext = body.permissions ?? found.permissions;
      if (!validRolePermissions(permissionsNext) || permissionsNext.length === 0) {
        return problem("validation_failed", {
          errors: [{ pointer: "/permissions", code: "validation_failed" }],
        });
      }
      const scopeError = roleScopeError(permissionsNext, body.nodes ?? found.nodes);
      if (scopeError !== undefined) return scopeError;
      // D52: a role held by a user the actor does not dominate cannot be narrowed.
      const holders = Object.values(state.accounts).filter((entry) =>
        entry.role_ids.includes(found.id),
      );
      if (
        (body.permissions !== undefined || body.nodes !== undefined) &&
        holders.some((entry) => entry.protected === true)
      ) {
        return problem("target_not_dominated");
      }
      const name = body.name?.trim();
      if (name !== undefined && state.roles.some((r) => r.name === name && r.id !== found.id)) {
        return problem("conflict");
      }
      if (name !== undefined) found.name = name;
      if (body.description !== undefined) found.description = body.description;
      found.permissions = permissionsNext.toSorted();
      if (body.nodes !== undefined) found.nodes = body.nodes;
      save();
      return json(withCounts(found));
    }),
    onDelete("/api/application/roles/{role_id}", ({ params }) => {
      const refused = gate("admin.roles.manage", false);
      if (refused !== undefined) return refused;
      const found = state.roles.find((candidate) => candidate.id === params.role_id);
      if (found === undefined) return problem("not_found");
      if (withCounts(found).user_count > 0) return problem("role_in_use");
      state.roles = state.roles.filter((candidate) => candidate.id !== found.id);
      save();
      return new HttpResponse(null, { status: 204 });
    }),

    // --- Users (D8, D9, D25, D26, D40) --------------------------------------------------
    onGet("/api/application/users", async ({ request }) => {
      const refused = gate("admin.users.read");
      if (refused !== undefined) return refused;
      if (hang()) await delay("infinite");
      const search = new URL(request.url).searchParams;
      const text = search.get("query");
      if (text !== null && text.trim().length < 2) {
        return problem("validation_failed", {
          errors: [{ pointer: "/query", code: "validation_failed" }],
        });
      }
      const needle = (text ?? "").trim().toLowerCase();
      const suspended = search.get("suspended");
      const rootAdmin = search.get("root_admin");
      const roleId = search.get("role_id");
      const limit = Math.min(100, Number(search.get("limit") ?? "50") || 50);
      const offset = Number(search.get("cursor") ?? "0") || 0;
      const all = ctx
        .core()
        .users.filter(
          (entry) =>
            needle === "" ||
            entry.username.startsWith(needle) ||
            entry.email.toLowerCase().startsWith(needle),
        )
        .filter(
          (entry) =>
            suspended === null ||
            (account(entry.id).suspended_at !== null) === (suspended === "true"),
        )
        .filter((entry) => rootAdmin === null || entry.root_admin === (rootAdmin === "true"))
        .filter((entry) => roleId === null || account(entry.id).role_ids.includes(roleId))
        .map((entry) => ({
          ...entry,
          suspended: account(entry.id).suspended_at !== null,
          roles: roleRefs(account(entry.id).role_ids),
        }));
      const data = all.slice(offset, offset + limit);
      return json({
        data,
        next_cursor: offset + limit < all.length ? String(offset + limit) : null,
      });
    }),
    onGet("/api/application/users/{user_id}", async ({ params }) => {
      const refused = gate("admin.users.read");
      if (refused !== undefined) return refused;
      if (hang()) await delay("infinite");
      const found = adminUser(params.user_id);
      return found === undefined ? problem("not_found") : json(found);
    }),
    onPost("/api/application/users", async ({ request }) => {
      const refused = gate("admin.users.manage", false);
      if (refused !== undefined) return refused;
      const body = await request.json();
      if (!/^[a-z0-9][a-z0-9_.-]{2,31}$/.test(body.username)) {
        return problem("validation_failed", {
          errors: [{ pointer: "/username", code: "validation_failed" }],
        });
      }
      const users = ctx.core().users;
      if (users.some((entry) => entry.username === body.username || entry.email === body.email)) {
        return problem("conflict");
      }
      if (body.password === undefined && !deps.mailConfigured()) {
        return problem("mail_not_configured");
      }
      if ((body.role_ids ?? []).length > 20) return problem("role_limit_reached");
      const id = ctx.nextId("usr");
      users.push({
        id,
        username: body.username,
        email: body.email,
        root_admin: false,
        setup_pending: body.password === undefined,
        created_at: ctx.now(),
      });
      state.accounts[id] = {
        email_verified: false,
        suspended_at: null,
        has_password: body.password !== undefined,
        mfa_enabled: false,
        role_ids: body.role_ids ?? [],
      };
      ctx.save();
      save();
      const created = adminUser(id);
      return created === undefined ? problem("internal") : json(created, 201);
    }),
    onPatch("/api/application/users/{user_id}", async ({ params, request }) => {
      const refused = gate("admin.users.manage", false);
      if (refused !== undefined) return refused;
      const self = params.user_id === ctx.user().id;
      const target = targetRefusal(params.user_id);
      if (target !== undefined) return target;
      const body = await request.json();
      if (self && (body.suspended !== undefined || body.role_ids !== undefined)) {
        return problem("forbidden");
      }
      if (
        (body.email_verified !== undefined || body.password !== undefined) &&
        !deps.sudoActive()
      ) {
        return problem("sudo_required");
      }
      const entry = ctx.core().users.find((candidate) => candidate.id === params.user_id);
      if (entry === undefined) return problem("not_found");
      const extra = account(entry.id);
      if (
        body.suspended === true &&
        entry.root_admin &&
        activeRoots().filter((id) => id !== entry.id).length === 0
      ) {
        return problem("last_root_admin");
      }
      if (body.username !== undefined) {
        if (!/^[a-z0-9][a-z0-9_.-]{2,31}$/.test(body.username)) {
          return problem("validation_failed", {
            errors: [{ pointer: "/username", code: "validation_failed" }],
          });
        }
        if (ctx.core().users.some((u) => u.username === body.username && u.id !== entry.id)) {
          return problem("conflict");
        }
        entry.username = body.username;
      }
      if (body.email !== undefined) {
        entry.email = body.email;
        extra.email_verified = false;
      }
      if (body.email_verified === true) extra.email_verified = true;
      if (body.password !== undefined) extra.has_password = true;
      if (body.suspended !== undefined) {
        extra.suspended_at = body.suspended ? (extra.suspended_at ?? ctx.now()) : null;
      }
      if (body.role_ids !== undefined) {
        if (body.role_ids.length > 20) return problem("role_limit_reached");
        if (body.role_ids.some((id) => !state.roles.some((candidate) => candidate.id === id))) {
          return problem("validation_failed", {
            errors: [{ pointer: "/role_ids", code: "validation_failed" }],
          });
        }
        extra.role_ids = [...body.role_ids];
      }
      ctx.save();
      save();
      const next = adminUser(entry.id);
      return next === undefined ? problem("internal") : json(next);
    }),
    onDelete("/api/application/users/{user_id}", ({ params }) => {
      const refused = gate("admin.users.manage", false);
      if (refused !== undefined) return refused;
      if (params.user_id === ctx.user().id) return problem("forbidden");
      const target = targetRefusal(params.user_id);
      if (target !== undefined) return target;
      if (ctx.servers().some((server) => server.owner_id === params.user_id)) {
        return problem("account_owns_servers");
      }
      const core = ctx.core();
      const entry = core.users.find((candidate) => candidate.id === params.user_id);
      if (
        entry?.root_admin === true &&
        activeRoots().filter((id) => id !== entry.id).length === 0
      ) {
        return problem("last_root_admin");
      }
      core.users = core.users.filter((candidate) => candidate.id !== params.user_id);
      delete state.accounts[params.user_id];
      ctx.save();
      save();
      return new HttpResponse(null, { status: 204 });
    }),
    onPost("/api/application/users/{user_id}/mfa/reset", ({ params }) => {
      const refused = gate("admin.users.manage", false);
      if (refused !== undefined) return refused;
      if (params.user_id === ctx.user().id) return problem("forbidden");
      const target = targetRefusal(params.user_id);
      if (target !== undefined) return target;
      if (!deps.sudoActive()) return problem("sudo_required");
      account(params.user_id).mfa_enabled = false;
      save();
      return new HttpResponse(null, { status: 204 });
    }),
    onPut("/api/application/users/{user_id}/root", async ({ params, request }) => {
      const refused = gate("admin.users.manage", false);
      if (refused !== undefined) return refused;
      if (params.user_id === ctx.user().id) return problem("forbidden");
      const target = targetRefusal(params.user_id);
      if (target !== undefined) return target;
      if (!deps.sudoActive()) return problem("sudo_required");
      const body = await request.json();
      const entry = ctx.core().users.find((candidate) => candidate.id === params.user_id);
      if (entry === undefined) return problem("not_found");
      if (!body.root_admin && entry.root_admin) {
        if (activeRoots().filter((id) => id !== entry.id).length === 0) {
          return problem("last_root_admin");
        }
      }
      entry.root_admin = body.root_admin;
      ctx.save();
      save();
      const next = adminUser(entry.id);
      return next === undefined ? problem("internal") : json(next);
    }),
    onPost("/api/application/users/{user_id}/account-setup/resend", ({ params }) => {
      const refused = gate("admin.users.setup", false);
      if (refused !== undefined) return refused;
      const target = targetRefusal(params.user_id);
      if (target !== undefined) return target;
      const entry = ctx.core().users.find((candidate) => candidate.id === params.user_id);
      if (entry === undefined) return problem("not_found");
      if (!entry.setup_pending) return problem("user_not_setup_pending");
      if (!deps.mailConfigured()) return problem("mail_not_configured");
      return json({}, 202);
    }),

    // --- User export (TASK-0490; FT-P1 admin part): AccountExport attachment, sudo ------
    onGet("/api/application/users/{user_id}/export", ({ params }) => {
      if (!ctx.signedIn()) return problem("unauthorized");
      if (!deps.sudoActive()) return problem("sudo_required");
      const refused = gate("admin.users.export", false);
      if (refused !== undefined) return refused;
      const limited = deps.spendExport();
      if (limited !== undefined) return limited;
      const entry = ctx.core().users.find((candidate) => candidate.id === params.user_id);
      if (entry === undefined) return problem("not_found");
      if (!dominates(entry.id)) return problem("target_not_dominated");
      const now = Date.now();
      const extra = account(entry.id);
      const redacted = !deps.can("admin.activity.ips");
      const exportedAt = new Date(now).toISOString();
      const body: Schemas["AccountExport"] = {
        format: "halvo.account-export.v1",
        exported_at: exportedAt,
        account: {
          id: entry.id,
          username: entry.username,
          email: entry.email,
          root_admin: entry.root_admin,
          email_verified: extra.email_verified,
          has_password: extra.has_password,
          timezone: "Europe/Berlin",
          language: "de",
          preferences: {
            navigation: "sidebar",
            console_font_family: "system",
            console_font_size: 14,
            console_scrollback: 5000,
            graph_period_minutes: 5,
            units: null,
          },
          security_notices: true,
          sftp: { password_login: true },
          created_at: entry.created_at,
        },
        mfa: {
          factors: extra.mfa_enabled ? ["totp"] : [],
          passkeys: 0,
          recovery_codes_remaining: extra.mfa_enabled ? 10 : 0,
          required: false,
          email_verified: extra.email_verified,
        },
        passkeys: [],
        identities: [],
        sessions: [
          {
            id: "ses_01jd00000000000000000000e1",
            device_label: "Firefox on Linux",
            ip: redacted ? null : "198.51.100.23",
            user_agent: "Mozilla/5.0 (mock)",
            created_at: entry.created_at,
            last_seen_at: exportedAt,
            remember: false,
            current: false,
            state: "authenticated",
            auth_method: "password",
          },
        ],
        api_keys: [
          {
            id: "key_01jd00000000000000000000e1",
            kind: "account",
            prefix: "hlv0mock",
            description: "Backup script",
            allowed_ips: redacted ? [] : ["198.51.100.0/24"],
            ...(redacted ? { allowed_ips_redacted: true as const } : {}),
            expires_at: null,
            last_used_at: exportedAt,
            last_used_ip: redacted ? null : "198.51.100.23",
            created_at: entry.created_at,
          },
        ],
        ssh_keys: [],
        servers: [],
        activity: [],
        ...(redacted ? { ip_redacted: true as const } : {}),
        truncated: [],
      };
      return new Response(JSON.stringify(body), {
        status: 200,
        headers: {
          "Content-Type": "application/json",
          "Content-Disposition": `attachment; filename="halvo-account-export-${exportedAt.slice(0, 10)}.json"`,
          "Cache-Control": "no-store",
        },
      });
    }),

    // --- Health (D10, D11, D35) ---------------------------------------------------------
    onGet("/api/application/health", async () => {
      const refused = gate("admin.health.read");
      if (refused !== undefined) return refused;
      if (hang()) await delay("infinite");
      return json(state.health);
    }),
    onPost("/api/application/health/refresh", async () => {
      const refused = gate("admin.health.read", false);
      if (refused !== undefined) return refused;
      const actor = ctx.user().id;
      const last = state.refreshedBy[actor];
      const wait = last === undefined ? 0 : 60_000 - (Date.now() - last);
      if (wait > 0) return problem("rate_limited", { retryAfterSeconds: Math.ceil(wait / 1000) });
      await delay(300);
      state.refreshedBy[actor] = Date.now();
      const now = new Date().toISOString();
      const checks =
        state.health.checks.length === 0
          ? [check("database", "ok", "ok"), check("mail", "warning", "not_configured")]
          : state.health.checks.map((entry) => ({ ...entry, checked_at: now }));
      state.health = summarize(checks, now);
      save();
      return json(state.health);
    }),
    onPost("/api/application/health/token", () => {
      if (!ctx.signedIn()) return problem("unauthorized");
      if (!isRoot()) return problem("root_session_required");
      if (!deps.sudoActive()) return problem("sudo_required");
      const bytes = crypto.getRandomValues(new Uint8Array(32));
      const token = btoa(String.fromCharCode(...bytes))
        .replaceAll("+", "-")
        .replaceAll("/", "_")
        .replace(/=+$/, "");
      state.hasToken = true;
      save();
      return json({ token, created_at: ctx.now() }, 201);
    }),

    // --- Panel logs (D12, D34) ----------------------------------------------------------
    onGet("/api/application/logs", async () => {
      const refused = gate("admin.logs.read");
      if (refused !== undefined) return refused;
      if (hang()) await delay("infinite");
      return json({ data: state.logDays });
    }),
    onGet("/api/application/logs/{date}", async ({ params, request }) => {
      const refused = gate("admin.logs.read");
      if (refused !== undefined) return refused;
      if (!/^\d{4}-\d{2}-\d{2}$/.test(params.date)) {
        return problem("validation_failed", {
          errors: [{ pointer: "/date", code: "validation_failed" }],
        });
      }
      const index = state.logDays.findIndex((day) => day.date === params.date);
      const day = state.logDays[index];
      if (day === undefined) return problem("logs_not_found");
      await delay(150);
      const search = new URL(request.url).searchParams;
      const minimum = LEVEL_RANK[(search.get("level") ?? "debug").toUpperCase()] ?? 0;
      const limit = Math.min(1000, Number(search.get("limit") ?? "200") || 200);
      const offset = Number(search.get("cursor") ?? "0") || 0;
      const lines = linesOf(day, index).filter((line) => {
        const level = (JSON.parse(line) as { level?: string }).level ?? "INFO";
        return (LEVEL_RANK[level] ?? 1) >= minimum;
      });
      return json({
        date: day.date,
        lines: lines.slice(offset, offset + limit),
        next_cursor: offset + limit < lines.length ? String(offset + limit) : null,
      });
    }),
    onDelete("/api/application/logs/{date}", ({ params }) => {
      const refused = gate("admin.settings.manage", false);
      if (refused !== undefined) return refused;
      if (params.date === today()) return problem("conflict");
      if (!state.logDays.some((day) => day.date === params.date)) return problem("logs_not_found");
      state.logDays = state.logDays.filter((day) => day.date !== params.date);
      save();
      return new HttpResponse(null, { status: 204 });
    }),
    http.get("/api/application/logs/:date/download", ({ params }) => {
      if (!ctx.signedIn() || !deps.can("admin.logs.read")) return problem("forbidden");
      const index = state.logDays.findIndex((day) => day.date === params.date);
      const day = state.logDays[index];
      if (day === undefined) return problem("logs_not_found");
      return new HttpResponse(`${linesOf(day, index).join("\n")}\n`, {
        headers: {
          "Content-Type": "application/x-ndjson",
          "Content-Disposition": `attachment; filename="panel-${day.date}.jsonl"`,
        },
      });
    }),

    // --- Dashboards (D14, D31) ----------------------------------------------------------
    onGet("/api/application/dashboard", async () => {
      const refused = gateAny();
      if (refused !== undefined) return refused;
      if (hang()) await delay("infinite");
      return json(dashboard());
    }),
    onGet("/api/client/dashboard", () => {
      if (!ctx.signedIn()) return problem("unauthorized");
      const visible = ctx
        .servers()
        .filter((server) => grantsOf(ctx, server).includes("server.details.read"));
      const count = (predicate: (server: (typeof visible)[number]) => boolean) =>
        visible.filter(predicate).length;
      return json({
        servers: {
          total: visible.length,
          running: count((server) => server.runtime_state === "running" && !server.suspended),
          starting: count((server) => server.runtime_state === "starting"),
          stopping: count((server) => server.runtime_state === "stopping"),
          offline: count((server) => server.runtime_state === "offline" && !server.suspended),
          unknown: count((server) => server.runtime_state === "unknown"),
          installing: count((server) => server.provisioning !== "ready"),
          suspended: count((server) => server.suspended === true),
        },
      });
    }),

    // --- Branding (D17, D32) ------------------------------------------------------------
    onPut("/api/application/settings/branding/{asset}", async ({ params, request }) => {
      const refused = gate("admin.settings.manage", false);
      if (refused !== undefined) return refused;
      const asset = params.asset;
      const bytes = new Uint8Array(await request.arrayBuffer());
      const png = bytes[0] === 0x89 && bytes[1] === 0x50 && bytes[2] === 0x4e && bytes[3] === 0x47;
      const webp =
        String.fromCharCode(...bytes.slice(0, 4)) === "RIFF" &&
        String.fromCharCode(...bytes.slice(8, 12)) === "WEBP";
      const limit = asset === "logo" ? 512 * 1024 : 64 * 1024;
      if (bytes.length > limit || !(png || (asset === "logo" && webp))) {
        return problem("branding_invalid");
      }
      const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
      const width = png && bytes.length >= 24 ? view.getUint32(16) : 1;
      const height = png && bytes.length >= 24 ? view.getUint32(20) : 1;
      const max = asset === "logo" ? 1024 : 256;
      if (width > max || height > max) return problem("branding_invalid");
      images[asset] = bytes;
      state.branding[asset] = true;
      save();
      return json({
        asset,
        content_type: "image/png" as const,
        width,
        height,
        size_bytes: bytes.length,
        updated_at: ctx.now(),
      });
    }),
    onDelete("/api/application/settings/branding/{asset}", ({ params }) => {
      const refused = gate("admin.settings.manage", false);
      if (refused !== undefined) return refused;
      delete images[params.asset];
      state.branding[params.asset] = false;
      save();
      return new HttpResponse(null, { status: 204 });
    }),
    http.get("/branding/:file", ({ params }) => {
      const asset: Asset | undefined =
        params.file === "logo.png" ? "logo" : params.file === "favicon.png" ? "favicon" : undefined;
      const bytes = asset === undefined ? undefined : images[asset];
      if (bytes === undefined) return problem("not_found");
      return new HttpResponse(bytes.slice().buffer, {
        headers: {
          "Content-Type": "image/png",
          "Content-Security-Policy": "default-src 'none'",
          "X-Content-Type-Options": "nosniff",
        },
      });
    }),
  ];
}
