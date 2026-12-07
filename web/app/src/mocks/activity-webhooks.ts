// The SPEC-0008 activity and webhook part of the MSW-backed preview
// (TASK-0074): server activity with the D4 projection (sub_ membership IDs,
// the owner marker, hidden admins), the admin audit log with its filters, and
// server and global webhooks with deliveries, test sends and secret rotation.
// Typed from the generated client like panel.ts; it follows the spec closely
// enough to drive the UI, not to replace the panel's tests.
//
// Like the panel, the mock never keeps a header value or a secret: headers are
// stored as names with `has_value`, the secret is generated for the one
// response that shows it. Test sends steer by the endpoint host: `fail.…`
// answers 503, `down.…` does not answer; like the panel, they are not logged.
import type { HttpHandler } from "msw";
import type { ServerActivityEvent } from "@/features/activity/activity-model";
import {
  isProtectedHeader,
  subscribableEvents,
  templateProblem,
  type Webhook,
  type WebhookCreated,
  type WebhookDelivery,
  type WebhookScope,
} from "@/features/webhooks/webhook-model";
import type { Schemas } from "@/lib/api";
import { makeActivityEvent, mockAccountActivity } from "@/mocks/auth-flows";
import { type CoreOpsContext, grantsOf, reachable } from "@/mocks/core-ops";
import { json, onDelete, onGet, onPatch, onPost, problem } from "@/mocks/http";

type ActivityEvent = Schemas["ActivityEvent"];

const LOBBY = "srv_01jd0000000000000000000001";
const SURVIVAL = "srv_01jd0000000000000000000002";
const LONG_SERVER = "Survival-Weltenbummler-Hauptserver-mit-sehr-langem-Namen";

export interface WebhookMockState {
  webhooks: Webhook[];
  deliveries: Record<string, WebhookDelivery[]>;
  /** Test sends per webhook in the current minute (D26: five). */
  tests: Record<string, number>;
  counter: number;
}

function id(prefix: string, n: number): string {
  return `${prefix}_01jd${String(n).padStart(22, "0")}`;
}

export function makeWebhook(overrides: Partial<Webhook> = {}): Webhook {
  return {
    id: id("whk", 1),
    scope: "server",
    server_id: LOBBY,
    name: "Discord #server-status",
    description: "",
    type: "discord",
    endpoint_display: "https://discord.com/…",
    events: ["server:power.start", "server:power.stop", "server:crashed"],
    payload_template: null,
    headers: [],
    secret_version: 1,
    active: true,
    deactivated_reason: null,
    created_at: "2026-11-20T08:00:00Z",
    ...overrides,
  };
}

export function makeDelivery(overrides: Partial<WebhookDelivery> = {}): WebhookDelivery {
  return {
    id: id("whd", 1),
    event: "server:power.start",
    state: "sent",
    status_code: 204,
    attempts: 1,
    secret_version: 1,
    created_at: "2026-11-24T09:58:00Z",
    last_attempt_at: "2026-11-24T09:58:01Z",
    payload: JSON.stringify({
      event: "server:power.start",
      occurred_at: "2026-11-24T09:58:00Z",
      actor: { kind: "user", id: "owner" },
      subjects: [{ type: "server", id: LOBBY }],
      properties: { source: "api" },
      server: { id: LOBBY, name: "Lobby" },
    }),
    ...overrides,
  };
}

export function initialWebhooks(withData: boolean): WebhookMockState {
  if (!withData) return { webhooks: [], deliveries: {}, tests: {}, counter: 100 };
  const discord = makeWebhook();
  const monitoring = makeWebhook({
    id: id("whk", 2),
    name: "Überwachung der Sicherungen im Rechenzentrum Frankfurt am Main (Bereitschaftsdienst)",
    description: "Meldet fehlgeschlagene Sicherungen an das Bereitschaftsteam.",
    type: "regular",
    endpoint_display: "https://hooks.beispiel-ueberwachung.example/…",
    events: ["server:backup.complete", "server:backup.fail", "server:backup.restore-fail"],
    payload_template: '{\n  "text": "{{event}} on {{server.name}}"\n}\n',
    headers: [{ name: "X-Api-Key", has_value: true }],
    secret_version: 3,
    active: false,
    deactivated_reason: "consecutive_failures",
  });
  const global = makeWebhook({
    id: id("whk", 3),
    scope: "global",
    server_id: null,
    name: "Audit-Export",
    type: "regular",
    endpoint_display: "https://siem.example.com/…",
    events: ["admin:server.create", "admin:server.delete", "auth:login.failed"],
    headers: [{ name: "Authorization", has_value: true }],
  });
  const markup = '<img src=x onerror="window.__xss=1"><b>bold</b>';
  const deliveries: WebhookDelivery[] = [
    makeDelivery({
      id: id("whd", 9),
      state: "pending",
      status_code: null,
      attempts: 0,
      secret_version: null,
      last_attempt_at: null,
    }),
    makeDelivery({
      id: id("whd", 8),
      event: "server:crashed",
      state: "failed",
      status_code: 404,
      payload: JSON.stringify({ embeds: [{ title: "Server crashed", description: markup }] }),
    }),
    makeDelivery({ id: id("whd", 7), state: "failed", status_code: null, attempts: 3 }),
    makeDelivery({
      id: id("whd", 6),
      state: "sent",
      status_code: 429,
      attempts: 5,
      secret_version: 1,
    }),
    ...Array.from({ length: 56 }, (_, index) =>
      makeDelivery({
        id: id("whd", 200 - index),
        created_at: new Date(Date.UTC(2026, 10, 23, 23, 0) - index * 3_600_000).toISOString(),
        event: index % 2 === 0 ? "server:power.start" : "server:power.stop",
      }),
    ),
  ];
  return {
    webhooks: [discord, monitoring, global],
    deliveries: {
      [discord.id]: deliveries,
      [monitoring.id]: [
        makeDelivery({
          id: id("whd", 20),
          event: "server:backup.fail",
          state: "failed",
          status_code: 500,
          attempts: 1,
          secret_version: 3,
        }),
      ],
    },
    tests: {},
    counter: 300,
  };
}

/** The Lobby's activity in the server projection (D4): 62 events, so a second page exists. */
export function mockServerActivity(serverId: string): ServerActivityEvent[] {
  const server = {
    type: "server" as const,
    id: serverId,
    name: serverId === LOBBY ? "Lobby" : LONG_SERVER,
  };
  const base = (overrides: Partial<ServerActivityEvent>): ServerActivityEvent => ({
    id: 1,
    occurred_at: "2026-11-24T09:15:00Z",
    event: "server:power.start",
    actor: { kind: "user", id: "owner", name: null },
    subjects: [server],
    properties: { source: "api" },
    ip: null,
    batch_id: null,
    reported_by_node: false,
    ...overrides,
  });
  const named: ServerActivityEvent[] = [
    base({
      id: 900,
      occurred_at: "2026-11-24T10:05:00Z",
      event: "server:sftp.write",
      actor: { kind: "user", id: "sub_01jd0000000000000000000002", name: null },
      subjects: [server, { type: "user", id: "sub_01jd0000000000000000000002", name: null }],
      properties: {
        file_count: 23,
        paths: [
          "<img src=x onerror=alert(1)>.yml",
          "plugins/Sicherungskopien-der-Hauptwelt-vom-Wochenende-mit-sehr-langem-Namen/config.yml",
        ],
        samples_truncated: true,
      },
      reported_by_node: true,
    }),
    base({
      id: 899,
      occurred_at: "2026-11-24T10:01:00Z",
      event: "server:crashed",
      actor: { kind: "node", id: "node_01jd0000000000000000000001", name: "Frankfurt-1" },
      properties: { exit_code: 137, exit_reason: "oom_killed", buffered_line_count: 412 },
      reported_by_node: true,
    }),
    base({
      id: 898,
      occurred_at: "2026-11-24T09:58:00Z",
      event: "server:console.command",
      actor: { kind: "user", id: "sub_01jd0000000000000000000001", name: null },
      properties: { length: 18, source: "websocket" },
      reported_by_node: true,
    }),
    base({
      id: 897,
      occurred_at: "2026-11-24T09:40:00Z",
      event: "server:subuser.update",
      subjects: [
        server,
        { type: "user", id: "sub_01jd0000000000000000000002", name: null },
        { type: "subuser", id: "sub_01jd0000000000000000000002", name: null },
      ],
      properties: { added_count: 3, removed_count: 1 },
    }),
    base({
      id: 896,
      occurred_at: "2026-11-24T09:30:00Z",
      event: "server:backup.fail",
      actor: { kind: "system", id: null, name: null },
      subjects: [
        server,
        { type: "backup", id: "bkp_01jd0000000000000000000001", name: "Wochenend-Sicherung" },
      ],
      properties: { error_type: "urn:halvo:problem:backup_failed" },
    }),
    base({
      id: 895,
      occurred_at: "2026-11-24T09:20:00Z",
      event: "server:webhook.create",
      subjects: [server, { type: "webhook", id: id("whk", 1), name: "Discord #server-status" }],
      properties: { name: "Discord #server-status", endpoint_origin: "https://discord.com" },
    }),
  ];
  const power = Array.from({ length: 56 }, (_, index) =>
    base({
      id: 894 - index,
      occurred_at: new Date(Date.UTC(2026, 10, 23, 23, 0) - index * 3_600_000).toISOString(),
      event: index % 3 === 0 ? "server:power.stop" : "server:power.start",
      properties: { source: index % 4 === 0 ? "schedule" : "api" },
    }),
  );
  return [...named, ...power];
}

/** The audit log of the mock instance: admin actions plus the account events. */
export function mockAuditLog(): ActivityEvent[] {
  const admin = { kind: "user" as const, id: "usr_01jd0000000000000000000001", name: "admin" };
  const adminEvents: ActivityEvent[] = [
    makeActivityEvent({
      id: 1000,
      occurred_at: "2026-11-24T11:00:00Z",
      event: "admin:settings.update",
      actor: admin,
      subjects: [],
      properties: { changed: ["mail.host", "mail.port", "activity.retention_days"] },
    }),
    makeActivityEvent({
      id: 999,
      occurred_at: "2026-11-24T10:50:00Z",
      event: "admin:server.create",
      actor: admin,
      subjects: [
        { type: "server", id: SURVIVAL, name: LONG_SERVER },
        { type: "node", id: "node_01jd0000000000000000000001", name: "Frankfurt-1" },
        { type: "egg", id: "egg_01jd0000000000000000000001", name: "Paper" },
      ],
      properties: {
        node_id: "node_01jd0000000000000000000001",
        egg_id: "egg_01jd0000000000000000000001",
      },
    }),
    // TASK-0286: four failed sign-ins from one address collapse into a run; the
    // fifth comes from another address and stays its own row.
    ...[0, 1, 2, 3].map((index) =>
      makeActivityEvent({
        id: 998 - index,
        occurred_at: new Date(Date.UTC(2026, 10, 24, 10, 40 - index * 2)).toISOString(),
        event: "auth:login.failed",
        actor: { kind: "user", id: null, name: null },
        subjects: [{ type: "user", id: "usr_01jd0000000000000000000002", name: "player" }],
        properties: { reason: "invalid_credentials" },
        ip: "2001:db8:85a3::8a2e:370:7334",
      }),
    ),
    makeActivityEvent({
      id: 994,
      occurred_at: "2026-11-24T10:31:00Z",
      event: "auth:login.failed",
      actor: { kind: "user", id: null, name: null },
      subjects: [{ type: "user", id: "usr_01jd0000000000000000000002", name: "player" }],
      properties: { reason: "invalid_credentials" },
      ip: "198.51.100.23",
    }),
    makeActivityEvent({
      id: 993,
      occurred_at: "2026-11-24T10:30:00Z",
      event: "admin:webhook.create",
      actor: admin,
      subjects: [{ type: "webhook", id: id("whk", 3), name: "Audit-Export" }],
      properties: { name: "Audit-Export", endpoint_origin: "https://siem.example.com" },
    }),
  ];
  return [...adminEvents, ...mockAccountActivity()];
}

function matchesAudit(event: ActivityEvent, params: URLSearchParams): boolean {
  const name = params.get("event");
  if (name !== null && event.event !== name) return false;
  const scope = params.get("scope");
  if (scope !== null) {
    const prefix = event.event.split(":")[0];
    const eventScope = prefix === "auth" ? "account" : prefix;
    if (eventScope !== scope) return false;
  }
  const actor = params.get("actor_id");
  if (actor !== null && event.actor.id !== actor) return false;
  const subjectType = params.get("subject_type");
  const subjectId = params.get("subject_id");
  if (
    (subjectType !== null || subjectId !== null) &&
    !event.subjects.some(
      (subject) =>
        (subjectType === null || subject.type === subjectType) &&
        (subjectId === null || subject.id === subjectId),
    )
  ) {
    return false;
  }
  const server = params.get("server_id");
  if (
    server !== null &&
    !event.subjects.some((subject) => subject.type === "server" && subject.id === server)
  ) {
    return false;
  }
  const since = params.get("since");
  if (since !== null && event.occurred_at < since) return false;
  const until = params.get("until");
  if (until !== null && event.occurred_at > until) return false;
  return true;
}

function paginate<T>(items: T[], request: Request, fallbackLimit = 50) {
  const params = new URL(request.url).searchParams;
  const start = Number(params.get("cursor") ?? "0");
  const limit = Number(params.get("limit") ?? String(fallbackLimit));
  return {
    data: items.slice(start, start + limit),
    next_cursor: start + limit < items.length ? String(start + limit) : null,
  };
}

/** 32 random bytes as unpadded base64url (43 characters, D59). */
function newSecret(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(32));
  return btoa(String.fromCharCode(...bytes))
    .replaceAll("+", "-")
    .replaceAll("/", "_")
    .replace(/=+$/u, "");
}

function displayOf(endpoint: string): string {
  const url = new URL(endpoint);
  const origin = `${url.protocol}//${url.host}`;
  return url.pathname !== "/" || url.search !== "" ? `${origin}/…` : origin;
}

export interface WebhookMockContext {
  core: CoreOpsContext;
  scenario: () => string;
  state: () => WebhookMockState;
  save: () => void;
}

export function createActivityWebhookHandlers(ctx: WebhookMockContext): HttpHandler[] {
  const { core } = ctx;
  const blocked = () => {
    if (!core.signedIn()) return problem("unauthorized");
    const scenario = ctx.scenario();
    if (scenario === "loading") return new Promise<never>(() => {});
    if (scenario === "error") return problem("internal");
    return undefined;
  };
  const nextId = (prefix: string) => {
    const state = ctx.state();
    state.counter += 1;
    return id(prefix, state.counter);
  };
  /** The server of a client route if the caller holds `permission` there. */
  const serverWith = (serverId: string, permission: string) => {
    const server = reachable(core, serverId);
    if (server === undefined) return { error: problem("not_found") };
    if (!grantsOf(core, server).includes(permission)) return { error: problem("forbidden") };
    return { server };
  };
  const inScope = (scope: WebhookScope) => (webhook: Webhook) =>
    scope.kind === "global"
      ? webhook.scope === "global"
      : webhook.scope === "server" && webhook.server_id === scope.serverId;
  const find = (scope: WebhookScope, webhookId: string) =>
    ctx.state().webhooks.find((webhook) => inScope(scope)(webhook) && webhook.id === webhookId);

  type CreateBody = Schemas["WebhookCreate"];
  type UpdateBody = Schemas["WebhookUpdate"];

  function checkCommon(
    scope: WebhookScope,
    body: {
      endpoint?: string | undefined;
      events?: string[] | undefined;
      payload_template?: string | null | undefined;
    },
    events: string[],
  ) {
    if (body.endpoint !== undefined) {
      let url: URL;
      try {
        url = new URL(body.endpoint);
      } catch {
        return problem("webhook_endpoint_refused", {
          detail: "The endpoint must be an absolute URL.",
        });
      }
      if (url.protocol !== "https:" && !(scope.kind === "global" && url.protocol === "http:")) {
        return problem("webhook_endpoint_refused", { detail: "The endpoint must use https." });
      }
      if (["localhost", "127.0.0.1", "[::1]"].includes(url.hostname)) {
        return problem("webhook_endpoint_refused", {
          detail: "Private and loopback endpoints are not allowed.",
        });
      }
    }
    if (body.events !== undefined) {
      const allowed = subscribableEvents(scope) as string[];
      const bad = body.events.findIndex((event) => !allowed.includes(event));
      if (body.events.length === 0 || bad >= 0) {
        return problem("validation_failed", {
          errors: [{ pointer: bad >= 0 ? `/events/${bad}` : "/events", code: "validation_failed" }],
        });
      }
    }
    if (
      typeof body.payload_template === "string" &&
      templateProblem(body.payload_template, events) !== undefined
    ) {
      return problem("webhook_template_invalid");
    }
    return undefined;
  }

  function create(scope: WebhookScope, body: CreateBody) {
    const state = ctx.state();
    const count = state.webhooks.filter(inScope(scope)).length;
    if (count >= (scope.kind === "global" ? 100 : 10)) return problem("webhook_limit_reached");
    if (body.name.trim() === "") {
      return problem("validation_failed", {
        errors: [{ pointer: "/name", code: "validation_failed" }],
      });
    }
    const failed = checkCommon(scope, body, body.events);
    if (failed !== undefined) return failed;
    const headers = body.headers ?? [];
    const protectedHeader = headers.find((header) => isProtectedHeader(header.name, scope));
    if (protectedHeader !== undefined) {
      return problem("webhook_header_protected", {
        detail: `The header ${protectedHeader.name} cannot be set on this webhook.`,
      });
    }
    const webhook: Webhook = {
      id: nextId("whk"),
      scope: scope.kind,
      server_id: scope.kind === "server" ? scope.serverId : null,
      name: body.name.trim(),
      description: body.description ?? "",
      type: body.type,
      endpoint_display: displayOf(body.endpoint),
      events: body.events,
      payload_template: body.payload_template ?? null,
      // Names only: the mock never keeps a header value (D42).
      headers: headers
        .map((header) => ({ name: header.name, has_value: header.value !== "" }))
        .sort((a, b) => a.name.toLowerCase().localeCompare(b.name.toLowerCase())),
      secret_version: 1,
      active: body.active ?? true,
      deactivated_reason: null,
      created_at: core.now(),
    };
    state.webhooks.push(webhook);
    state.deliveries[webhook.id] = [];
    ctx.save();
    const created: WebhookCreated = { ...webhook, secret: newSecret() };
    return json(created, 201);
  }

  function update(scope: WebhookScope, webhookId: string, body: UpdateBody) {
    const webhook = find(scope, webhookId);
    if (webhook === undefined) return problem("not_found");
    if (body.name !== undefined && body.name.trim() === "") {
      return problem("validation_failed", {
        errors: [{ pointer: "/name", code: "validation_failed" }],
      });
    }
    const events = body.events ?? webhook.events;
    const template =
      body.payload_template === undefined ? webhook.payload_template : body.payload_template;
    const failed = checkCommon(scope, { ...body, payload_template: template }, events);
    if (failed !== undefined) return failed;
    let headers = webhook.headers;
    if (body.headers !== undefined) {
      for (const [name, action] of Object.entries(body.headers)) {
        const existing = headers.find((header) => header.name.toLowerCase() === name.toLowerCase());
        if (action !== null && "keep" in action) {
          if (existing === undefined) return problem("webhook_header_unknown");
          continue;
        }
        if (isProtectedHeader(name, scope)) {
          return problem("webhook_header_protected", {
            detail: `The header ${name} cannot be set on this webhook.`,
          });
        }
        headers = headers.filter((header) => header !== existing);
        if (action !== null) headers = [...headers, { name, has_value: action.value !== "" }];
      }
      if (headers.length > 16) {
        return problem("validation_failed", {
          errors: [{ pointer: "/headers", code: "validation_failed" }],
        });
      }
      headers = headers.toSorted((a, b) =>
        a.name.toLowerCase().localeCompare(b.name.toLowerCase()),
      );
    }
    Object.assign(webhook, {
      ...(body.name !== undefined ? { name: body.name.trim() } : {}),
      ...(body.description !== undefined ? { description: body.description } : {}),
      ...(body.type !== undefined ? { type: body.type } : {}),
      ...(body.endpoint !== undefined ? { endpoint_display: displayOf(body.endpoint) } : {}),
      events,
      payload_template: template,
      headers,
      ...(body.active !== undefined
        ? {
            active: body.active,
            deactivated_reason: body.active ? null : webhook.deactivated_reason,
          }
        : {}),
    });
    ctx.save();
    return json(webhook);
  }

  function remove(scope: WebhookScope, webhookId: string) {
    const state = ctx.state();
    const webhook = find(scope, webhookId);
    if (webhook === undefined) return problem("not_found");
    state.webhooks = state.webhooks.filter((candidate) => candidate !== webhook);
    ctx.save();
    return new Response(null, { status: 204 });
  }

  function test(scope: WebhookScope, webhookId: string) {
    const state = ctx.state();
    const webhook = find(scope, webhookId);
    if (webhook === undefined) return problem("not_found");
    const sent = state.tests[webhookId] ?? 0;
    if (sent >= 5) return problem("rate_limited", { retryAfterSeconds: 60 });
    state.tests[webhookId] = sent + 1;
    const host = new URL(webhook.endpoint_display.replace("/…", "/")).hostname;
    const down = host.startsWith("down.");
    const statusCode = down ? null : host.startsWith("fail.") ? 503 : 204;
    // D26, TASK-0071 `TestSend`: a synchronous send with no stored delivery.
    ctx.save();
    return json({
      status_code: statusCode,
      duration_ms: down ? 10_000 : 184,
      error_type: down ? "urn:halvo:problem:webhook_endpoint_refused" : null,
      secret_version: webhook.secret_version,
    });
  }

  function rotate(scope: WebhookScope, webhookId: string) {
    const webhook = find(scope, webhookId);
    if (webhook === undefined) return problem("not_found");
    webhook.secret_version += 1;
    ctx.save();
    const rotated: WebhookCreated = { ...webhook, secret: newSecret() };
    return json(rotated);
  }

  function deliveries(scope: WebhookScope, webhookId: string, request: Request) {
    const webhook = find(scope, webhookId);
    if (webhook === undefined) return problem("not_found");
    return json(paginate(ctx.state().deliveries[webhookId] ?? [], request));
  }

  const redeliveryCalls = new Map<
    string,
    { webhookId: string; sourceId: string; delivery: WebhookDelivery }
  >();

  function redeliver(scope: WebhookScope, webhookId: string, sourceId: string, request: Request) {
    const webhook = find(scope, webhookId);
    if (webhook === undefined) return problem("not_found");
    const key = request.headers.get("Idempotency-Key");
    const callKey = `${core.user().id}:${key}`;
    const saved = key === null ? undefined : redeliveryCalls.get(callKey);
    if (saved !== undefined) {
      return saved.webhookId === webhookId && saved.sourceId === sourceId
        ? json(saved.delivery, 201)
        : problem("idempotency_key_reused");
    }
    if (!webhook.active) return problem("conflict");
    const state = ctx.state();
    const source = state.deliveries[webhookId]?.find((item) => item.id === sourceId);
    if (source === undefined) return problem("not_found");
    const delivery: WebhookDelivery = {
      ...source,
      id: id("whd", state.counter++),
      state: "pending",
      status_code: null,
      attempts: 0,
      secret_version: null,
      last_attempt_at: null,
      created_at: new Date().toISOString(),
    };
    state.deliveries[webhookId]?.unshift(delivery);
    if (key !== null) redeliveryCalls.set(callKey, { webhookId, sourceId, delivery });
    ctx.save();
    return json(delivery, 201);
  }

  const global: WebhookScope = { kind: "global" };
  const adminOnly = () => (core.user().root_admin ? undefined : problem("forbidden"));
  const server = (serverId: string): WebhookScope => ({ kind: "server", serverId });

  return [
    onGet("/api/client/servers/{server_id}/activity", ({ params, request }) => {
      const stop = blocked();
      if (stop !== undefined) return stop;
      const access = serverWith(params.server_id, "server.activity.read");
      if (access.error !== undefined) return access.error;
      const event = new URL(request.url).searchParams.get("event");
      const all = ctx.scenario() === "empty" ? [] : mockServerActivity(params.server_id);
      return json(
        paginate(event === null ? all : all.filter((item) => item.event === event), request),
      );
    }),
    onGet("/api/application/activity", ({ request }) => {
      const stop = blocked() ?? adminOnly();
      if (stop !== undefined) return stop;
      const params = new URL(request.url).searchParams;
      const all = ctx.scenario() === "empty" ? [] : mockAuditLog();
      return json(
        paginate(
          all.filter((event) => matchesAudit(event, params)),
          request,
        ),
      );
    }),

    onGet("/api/application/webhooks", ({ request }) => {
      const stop = blocked() ?? adminOnly();
      if (stop !== undefined) return stop;
      return json(paginate(ctx.state().webhooks.filter(inScope(global)), request, 100));
    }),
    onPost("/api/application/webhooks", async ({ request }) => {
      const stop = blocked() ?? adminOnly();
      if (stop !== undefined) return stop;
      return create(global, await request.json());
    }),
    onGet("/api/application/webhooks/{webhook_id}", ({ params }) => {
      const stop = blocked() ?? adminOnly();
      if (stop !== undefined) return stop;
      const webhook = find(global, params.webhook_id);
      return webhook === undefined ? problem("not_found") : json(webhook);
    }),
    onPatch("/api/application/webhooks/{webhook_id}", async ({ params, request }) => {
      const stop = blocked() ?? adminOnly();
      if (stop !== undefined) return stop;
      return update(global, params.webhook_id, await request.json());
    }),
    onDelete("/api/application/webhooks/{webhook_id}", ({ params }) => {
      const stop = blocked() ?? adminOnly();
      if (stop !== undefined) return stop;
      return remove(global, params.webhook_id);
    }),
    onPost("/api/application/webhooks/{webhook_id}/test", ({ params }) => {
      const stop = blocked() ?? adminOnly();
      if (stop !== undefined) return stop;
      return test(global, params.webhook_id);
    }),
    onPost("/api/application/webhooks/{webhook_id}/rotate-secret", ({ params }) => {
      const stop = blocked() ?? adminOnly();
      if (stop !== undefined) return stop;
      return rotate(global, params.webhook_id);
    }),
    onGet("/api/application/webhooks/{webhook_id}/deliveries", ({ params, request }) => {
      const stop = blocked() ?? adminOnly();
      if (stop !== undefined) return stop;
      return deliveries(global, params.webhook_id, request);
    }),
    onPost(
      "/api/application/webhooks/{webhook_id}/deliveries/{delivery_id}/redeliver",
      ({ params, request }) => {
        const stop = blocked() ?? adminOnly();
        if (stop !== undefined) return stop;
        return redeliver(global, params.webhook_id, params.delivery_id, request);
      },
    ),

    onGet("/api/client/servers/{server_id}/webhooks", ({ params, request }) => {
      const stop = blocked();
      if (stop !== undefined) return stop;
      const access = serverWith(params.server_id, "server.webhooks.read");
      if (access.error !== undefined) return access.error;
      return json(
        paginate(ctx.state().webhooks.filter(inScope(server(params.server_id))), request, 100),
      );
    }),
    onPost("/api/client/servers/{server_id}/webhooks", async ({ params, request }) => {
      const stop = blocked();
      if (stop !== undefined) return stop;
      const access = serverWith(params.server_id, "server.webhooks.manage");
      if (access.error !== undefined) return access.error;
      return create(server(params.server_id), await request.json());
    }),
    onGet("/api/client/servers/{server_id}/webhooks/{webhook_id}", ({ params }) => {
      const stop = blocked();
      if (stop !== undefined) return stop;
      const access = serverWith(params.server_id, "server.webhooks.read");
      if (access.error !== undefined) return access.error;
      const webhook = find(server(params.server_id), params.webhook_id);
      return webhook === undefined ? problem("not_found") : json(webhook);
    }),
    onPatch(
      "/api/client/servers/{server_id}/webhooks/{webhook_id}",
      async ({ params, request }) => {
        const stop = blocked();
        if (stop !== undefined) return stop;
        const access = serverWith(params.server_id, "server.webhooks.manage");
        if (access.error !== undefined) return access.error;
        return update(server(params.server_id), params.webhook_id, await request.json());
      },
    ),
    onDelete("/api/client/servers/{server_id}/webhooks/{webhook_id}", ({ params }) => {
      const stop = blocked();
      if (stop !== undefined) return stop;
      const access = serverWith(params.server_id, "server.webhooks.manage");
      if (access.error !== undefined) return access.error;
      return remove(server(params.server_id), params.webhook_id);
    }),
    onPost("/api/client/servers/{server_id}/webhooks/{webhook_id}/test", ({ params }) => {
      const stop = blocked();
      if (stop !== undefined) return stop;
      const access = serverWith(params.server_id, "server.webhooks.manage");
      if (access.error !== undefined) return access.error;
      return test(server(params.server_id), params.webhook_id);
    }),
    onPost("/api/client/servers/{server_id}/webhooks/{webhook_id}/rotate-secret", ({ params }) => {
      const stop = blocked();
      if (stop !== undefined) return stop;
      const access = serverWith(params.server_id, "server.webhooks.manage");
      if (access.error !== undefined) return access.error;
      return rotate(server(params.server_id), params.webhook_id);
    }),
    onGet(
      "/api/client/servers/{server_id}/webhooks/{webhook_id}/deliveries",
      ({ params, request }) => {
        const stop = blocked();
        if (stop !== undefined) return stop;
        const access = serverWith(params.server_id, "server.webhooks.read");
        if (access.error !== undefined) return access.error;
        return deliveries(server(params.server_id), params.webhook_id, request);
      },
    ),
    onPost(
      "/api/client/servers/{server_id}/webhooks/{webhook_id}/deliveries/{delivery_id}/redeliver",
      ({ params, request }) => {
        const stop = blocked();
        if (stop !== undefined) return stop;
        const access = serverWith(params.server_id, "server.webhooks.manage");
        if (access.error !== undefined) return access.error;
        return redeliver(server(params.server_id), params.webhook_id, params.delivery_id, request);
      },
    ),
  ];
}
