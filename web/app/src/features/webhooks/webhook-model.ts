// Rules and request bodies of the webhook pages (SPEC-0008 D21–D27, D42,
// D46, D48, D50, D59). The checks mirror the panel's (TASK-0071,
// internal/panel/webhooks) so a mistake is shown at the field before saving;
// the panel still decides every request (S-01). No header value, endpoint or
// secret is ever kept beyond the form state of the page (T-B07, S-13).
import {
  type ActivityName,
  activityCatalog,
  activityTemplatePlaceholders,
} from "@halvo/api-client/activity";
import type { Schemas } from "@/lib/api";

export type Webhook = Schemas["Webhook"];
export type WebhookCreated = Schemas["WebhookCreated"];
export type WebhookDelivery = Schemas["WebhookDelivery"];
export type WebhookTestResult = Schemas["WebhookTestResult"];
export type WebhookType = Webhook["type"];
export type WebhookCreate = Schemas["WebhookCreate"];
export type WebhookUpdate = Schemas["WebhookUpdate"];
export type WebhookHeaderPatch = Schemas["WebhookHeaderPatch"];

/** Global webhooks (admin) or the webhooks of one server. */
export type WebhookScope = { kind: "global" } | { kind: "server"; serverId: string };

export const GLOBAL_SCOPE: WebhookScope = { kind: "global" };

/** Limits of D21, D24, D25 and the contract (WebhookCreate). */
export const WEBHOOK_LIMITS = {
  server: 10,
  global: 100,
  nameChars: 191,
  descriptionChars: 1024,
  endpointBytes: 2048,
  events: 128,
  headers: 16,
  headerNameBytes: 64,
  headerValueBytes: 1024,
  templateBytes: 16_384,
  templateDepth: 32,
  templateNodes: 4096,
  deliveriesPage: 50,
} as const;

function scopeKey(scope: WebhookScope): readonly string[] {
  return scope.kind === "global" ? ["global"] : ["server", scope.serverId];
}

export const webhookKeys = {
  all: (scope: WebhookScope) => ["webhooks", ...scopeKey(scope)] as const,
  list: (scope: WebhookScope) => ["webhooks", ...scopeKey(scope), "list"] as const,
  detail: (scope: WebhookScope, id: string) =>
    ["webhooks", ...scopeKey(scope), "detail", id] as const,
  deliveries: (scope: WebhookScope, id: string) =>
    ["webhooks", ...scopeKey(scope), "deliveries", id] as const,
  /** The most recent deliveries of one webhook, for its health on the list (P-05). */
  health: (scope: WebhookScope, id: string) =>
    ["webhooks", ...scopeKey(scope), "health", id] as const,
};

/** The limit of the scope (D21). */
export function webhookLimit(scope: WebhookScope): number {
  return scope.kind === "global" ? WEBHOOK_LIMITS.global : WEBHOOK_LIMITS.server;
}

/** A created or rotated webhook without its secret: the only form that may be cached. */
export function withoutSecret(created: WebhookCreated): Webhook {
  const { secret: _secret, ...webhook } = created;
  return webhook;
}

const byteLength = (value: string) => new TextEncoder().encode(value).length;

/**
 * D46 (9), the rule of `webhooks.SuggestType` (TASK-0071): an https endpoint
 * of Discord's webhook API (discord.com or discordapp.com, default port, path
 * under /api/webhooks/, no credentials) suggests the discord type at creation;
 * the user may override it.
 *
 * The raw string is read like Go's `url.Parse` + `EscapedPath()`, not through
 * WHATWG `URL`, which would normalize dot segments and backslashes and so
 * disagree with the panel (`/api/webhooks/../x` is discord there; a
 * backslash URL is not).
 */
export function suggestType(endpoint: string): WebhookType {
  // Go refuses ASCII control characters in a URL.
  for (const char of endpoint) {
    const code = char.codePointAt(0) ?? 0;
    if (code < 0x20 || code === 0x7f) return "regular";
  }
  const match = /^([A-Za-z][A-Za-z0-9+.-]*):\/\/([^/?#]*)([^?#]*)/u.exec(endpoint);
  if (match === null) return "regular";
  const [, scheme = "", authority = "", path = ""] = match;
  if (scheme.toLowerCase() !== "https" || authority.includes("@")) return "regular";
  const hostPort = /^([^:]*)(?::(\d*))?$/u.exec(authority);
  if (hostPort === null) return "regular";
  const host = (hostPort[1] ?? "").toLowerCase();
  const port = hostPort[2] ?? "";
  if (
    (host === "discord.com" || host === "discordapp.com") &&
    (port === "" || port === "443") &&
    path.startsWith("/api/webhooks/")
  ) {
    return "discord";
  }
  return "regular";
}

export type EndpointProblem = "empty" | "too_long" | "not_url" | "scheme" | "credentials";

/**
 * The syntax part of D22: an absolute https URL (http only for global
 * webhooks, where the panel allows it with `webhooks.allow_private_network`)
 * without credentials or a fragment, ≤ 2 048 bytes. Addresses are checked by
 * the panel (`webhook_endpoint_refused`).
 */
export function endpointProblem(
  endpoint: string,
  scope: WebhookScope,
): EndpointProblem | undefined {
  const value = endpoint.trim();
  if (value === "") return "empty";
  if (byteLength(value) > WEBHOOK_LIMITS.endpointBytes) return "too_long";
  let url: URL;
  try {
    url = new URL(value);
  } catch {
    return "not_url";
  }
  if (url.protocol !== "https:" && !(scope.kind === "global" && url.protocol === "http:")) {
    return "scheme";
  }
  if (url.username !== "" || url.password !== "" || value.includes("#")) return "credentials";
  return undefined;
}

/**
 * Whether a newly typed endpoint has another scheme, host or port than the
 * stored one, of which only the masked form is known. The panel then keeps no
 * stored header value (TASK-0687). False while the URL is empty or incomplete.
 */
export function originChanged(endpointDisplay: string, endpoint: string): boolean {
  try {
    return new URL(endpoint.trim()).origin !== new URL(endpointDisplay).origin;
  } catch {
    return false;
  }
}

/** The events a webhook of the scope may subscribe to (D21, D49; `subscribable` in TASK-0071). */
export function subscribableEvents(scope: WebhookScope): ActivityName[] {
  return activityCatalog
    .filter(
      (entry) =>
        entry.webhook &&
        !("test_only" in entry && entry.test_only) &&
        (scope.kind === "global" || (entry.scope === "server" && entry.name.startsWith("server:"))),
    )
    .map((entry) => entry.name)
    .sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
}

// --- Headers (D25, D46 (8), D48) ---

const PROTECTED_HEADERS = new Set([
  "host",
  "content-length",
  "content-type",
  "transfer-encoding",
  "connection",
  "upgrade",
  "te",
  "trailer",
  "cookie",
]);

/** Whether the panel refuses this header name on a webhook of the scope (case-insensitive). */
export function isProtectedHeader(name: string, scope: WebhookScope): boolean {
  const lower = name.toLowerCase();
  if (PROTECTED_HEADERS.has(lower) || lower.startsWith("proxy-") || lower.startsWith("x-halvo-")) {
    return true;
  }
  return lower === "authorization" && scope.kind !== "global";
}

export function isValidHeaderName(name: string): boolean {
  return /^[A-Za-z0-9-]{1,64}$/u.test(name);
}

/** ≤ 1 024 bytes, no control characters except HTAB (no CR/LF, D25). */
export function isValidHeaderValue(value: string): boolean {
  if (byteLength(value) > WEBHOOK_LIMITS.headerValueBytes) return false;
  for (const char of value) {
    const code = char.codePointAt(0) ?? 0;
    if ((code < 0x20 && code !== 0x09) || code === 0x7f) return false;
  }
  return true;
}

/** One row of the header editor. Values exist only while the form is open. */
export type HeaderRow =
  | {
      key: string;
      kind: "existing";
      name: string;
      mode: "keep" | "replace" | "remove";
      value: string;
    }
  | { key: string; kind: "new"; name: string; value: string };

/**
 * The rows as they apply to the endpoint of the draft: a new origin keeps no
 * stored value, so every kept header needs its value again. The draft itself
 * does not change, so the old endpoint brings the kept headers back.
 */
export function headersForOrigin(rows: readonly HeaderRow[], newOrigin: boolean): HeaderRow[] {
  return rows.map((row) =>
    newOrigin && row.kind === "existing" && row.mode === "keep" ? { ...row, mode: "replace" } : row,
  );
}

export type HeaderProblem =
  | "name_invalid"
  | "name_protected"
  | "name_duplicate"
  | "value_invalid"
  | "value_missing";

/** Problems per row key, plus whether the merged set exceeds 16 headers. */
export function headerProblems(
  rows: readonly HeaderRow[],
  scope: WebhookScope,
): { rows: Map<string, HeaderProblem>; tooMany: boolean } {
  const problems = new Map<string, HeaderProblem>();
  const seen = new Map<string, number>();
  for (const row of rows) {
    const lower = row.name.toLowerCase();
    seen.set(lower, (seen.get(lower) ?? 0) + 1);
  }
  for (const row of rows) {
    if (row.kind === "existing") {
      // An empty replacement would store no value; removing has its own option.
      if (row.mode === "replace" && row.value === "") problems.set(row.key, "value_missing");
      else if (row.mode === "replace" && !isValidHeaderValue(row.value)) {
        problems.set(row.key, "value_invalid");
      }
      continue;
    }
    if (!isValidHeaderName(row.name)) problems.set(row.key, "name_invalid");
    else if (isProtectedHeader(row.name, scope)) problems.set(row.key, "name_protected");
    else if ((seen.get(row.name.toLowerCase()) ?? 0) > 1) problems.set(row.key, "name_duplicate");
    else if (row.value === "") problems.set(row.key, "value_missing");
    else if (!isValidHeaderValue(row.value)) problems.set(row.key, "value_invalid");
  }
  const kept = rows.filter((row) => row.kind === "new" || row.mode !== "remove").length;
  return { rows: problems, tooMany: kept > WEBHOOK_LIMITS.headers };
}

/**
 * The D48 update object: `{value}` for a new or replaced header, `null` for a
 * removed one; kept headers are not named (they stay unchanged). Undefined
 * when nothing changes.
 */
export function headerPatch(
  rows: readonly HeaderRow[],
): Record<string, WebhookHeaderPatch> | undefined {
  const patch: Record<string, WebhookHeaderPatch> = {};
  for (const row of rows) {
    if (row.kind === "new") patch[row.name] = { value: row.value };
    else if (row.mode === "replace") patch[row.name] = { value: row.value };
    else if (row.mode === "remove") patch[row.name] = null;
  }
  return Object.keys(patch).length > 0 ? patch : undefined;
}

// --- Payload template (D24, D46 (5)) ---

/** The placeholder paths the subscribed events offer (the catalog allowlist of D24). */
export function allowedPlaceholders(events: readonly string[]): string[] {
  const allowed = new Set<string>();
  const table = activityTemplatePlaceholders as Record<string, readonly string[] | undefined>;
  for (const event of events) {
    for (const path of table[event] ?? []) allowed.add(path);
  }
  return [...allowed].sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
}

const PLACEHOLDER_PATH = /^[a-z0-9_.]{1,128}$/u;

/** The `{{path}}` placeholders of one string, scanned like the panel (literal `{{` otherwise). */
export function placeholdersIn(text: string): string[] {
  const found: string[] = [];
  let rest = text;
  for (;;) {
    const open = rest.indexOf("{{");
    if (open < 0) return found;
    const close = rest.indexOf("}}", open + 2);
    if (close < 0) return found;
    const path = rest.slice(open + 2, close);
    if (!PLACEHOLDER_PATH.test(path)) {
      rest = rest.slice(open + 2);
      continue;
    }
    found.push(path);
    rest = rest.slice(close + 2);
  }
}

export type TemplateProblem =
  | { kind: "too_large"; bytes: number }
  | { kind: "nul" }
  | { kind: "syntax"; line?: number; column?: number }
  | { kind: "too_deep" }
  | { kind: "too_many_nodes" }
  | { kind: "unknown_placeholders"; paths: string[] }
  | { kind: "no_events" };

/**
 * The save-time checks of D24 that the browser can make: valid JSON ≤ 16 KiB
 * without U+0000, depth ≤ 32, ≤ 4 096 nodes and only placeholders that a
 * subscribed event offers. The panel renders it against a sample event too
 * (`webhook_template_invalid`).
 */
export function templateProblem(
  source: string,
  events: readonly string[],
): TemplateProblem | undefined {
  const bytes = byteLength(source);
  if (bytes > WEBHOOK_LIMITS.templateBytes) return { kind: "too_large", bytes };
  if (source.includes("\u0000")) return { kind: "nul" };
  let parsed: unknown;
  try {
    parsed = JSON.parse(source);
  } catch (error) {
    return { kind: "syntax", ...syntaxLocation(source, error) };
  }
  let nodes = 0;
  let tooDeep = false;
  const paths = new Set<string>();
  const walk = (value: unknown, depth: number) => {
    nodes += 1;
    if (depth > WEBHOOK_LIMITS.templateDepth) {
      tooDeep = true;
      return;
    }
    if (typeof value === "string") {
      for (const path of placeholdersIn(value)) paths.add(path);
    } else if (Array.isArray(value)) {
      for (const item of value) walk(item, depth + 1);
    } else if (value !== null && typeof value === "object") {
      for (const item of Object.values(value)) walk(item, depth + 1);
    }
  };
  walk(parsed, 1);
  if (tooDeep) return { kind: "too_deep" };
  if (nodes > WEBHOOK_LIMITS.templateNodes) return { kind: "too_many_nodes" };
  if (paths.size > 0 && events.length === 0) return { kind: "no_events" };
  const allowed = new Set(allowedPlaceholders(events));
  const unknown = [...paths].filter((path) => !allowed.has(path)).sort();
  if (unknown.length > 0) return { kind: "unknown_placeholders", paths: unknown };
  return undefined;
}

/**
 * Where JSON.parse stopped, from its engine-specific message (V8: "position N"
 * or "line L column C", Firefox: "line L column C"); none when the engine says
 * nothing. The message itself is never shown: it is English and quotes input.
 */
export function syntaxLocation(source: string, error: unknown): { line?: number; column?: number } {
  const message = error instanceof Error ? error.message : "";
  const lineColumn = /line (\d+) column (\d+)/u.exec(message);
  if (lineColumn !== null) return { line: Number(lineColumn[1]), column: Number(lineColumn[2]) };
  const position = /position (\d+)/u.exec(message);
  if (position === null) return {};
  const before = source.slice(0, Number(position[1]));
  const lines = before.split("\n");
  return { line: lines.length, column: (lines.at(-1)?.length ?? 0) + 1 };
}

/** A starting template for the editor: a small JSON object with common placeholders. */
export const SAMPLE_TEMPLATE = `{
  "text": "{{event}} at {{occurred_at}}",
  "server": "{{server.name}}",
  "actor": "{{actor.id}}"
}
`;

// --- Form draft and request bodies ---

export interface WebhookDraft {
  name: string;
  description: string;
  /** Create: the endpoint. Edit: a new endpoint, or "" to keep the stored one. */
  endpoint: string;
  type: WebhookType;
  /** Whether the user picked the type themself (then the endpoint no longer preselects it). */
  typeChosen: boolean;
  events: string[];
  useTemplate: boolean;
  template: string;
  headers: HeaderRow[];
  active: boolean;
}

export function emptyDraft(): WebhookDraft {
  return {
    name: "",
    description: "",
    endpoint: "",
    type: "regular",
    typeChosen: false,
    events: [],
    useTemplate: false,
    template: SAMPLE_TEMPLATE,
    headers: [],
    active: true,
  };
}

export function draftFromWebhook(webhook: Webhook): WebhookDraft {
  return {
    name: webhook.name,
    description: webhook.description,
    endpoint: "",
    type: webhook.type,
    typeChosen: true,
    events: [...webhook.events],
    useTemplate: webhook.payload_template !== null,
    template: webhook.payload_template ?? SAMPLE_TEMPLATE,
    headers: webhook.headers.map((header) => ({
      key: `existing:${header.name}`,
      kind: "existing",
      name: header.name,
      mode: "keep",
      value: "",
    })),
    active: webhook.active,
  };
}

export function createBody(draft: WebhookDraft): WebhookCreate {
  return {
    name: draft.name.trim(),
    description: draft.description,
    type: draft.type,
    endpoint: draft.endpoint.trim(),
    events: draft.events,
    payload_template: draft.useTemplate ? draft.template : null,
    headers: draft.headers.map((row) => ({ name: row.name, value: row.value })),
    active: draft.active,
  };
}

/** Only the changed fields (D48: absent fields stay unchanged); undefined when nothing changed. */
export function updateBody(webhook: Webhook, draft: WebhookDraft): WebhookUpdate | undefined {
  const body: WebhookUpdate = {};
  if (draft.name.trim() !== webhook.name) body.name = draft.name.trim();
  if (draft.description !== webhook.description) body.description = draft.description;
  if (draft.type !== webhook.type) body.type = draft.type;
  if (draft.endpoint.trim() !== "") body.endpoint = draft.endpoint.trim();
  const sameEvents =
    draft.events.length === webhook.events.length &&
    draft.events.every((event) => webhook.events.includes(event));
  if (!sameEvents) body.events = draft.events;
  const template = draft.useTemplate ? draft.template : null;
  if (template !== webhook.payload_template) body.payload_template = template;
  const headers = headerPatch(draft.headers);
  if (headers !== undefined) body.headers = headers;
  if (draft.active !== webhook.active) body.active = draft.active;
  return Object.keys(body).length > 0 ? body : undefined;
}

/** Pretty-prints a delivered body when it is JSON; otherwise returns it unchanged (as text). */
export function formatPayload(payload: string): string {
  try {
    return JSON.stringify(JSON.parse(payload), null, 2);
  } catch {
    return payload;
  }
}

// --- Delivery health (TASK-0295, page audit P-05) ---

/** How many of the most recent deliveries the list reads per webhook. */
export const HEALTH_SAMPLE = 10;

/**
 * The host of a masked endpoint (`https://discord.com/…` → `discord.com`):
 * the list shows where events go without the path. Anything that does not
 * look like `scheme://host` is shown as it came.
 */
export function endpointHost(endpointDisplay: string): string {
  const match = /^[A-Za-z][A-Za-z0-9+.-]*:\/\/([^/?#…]+)/u.exec(endpointDisplay);
  return match?.[1] ?? endpointDisplay;
}

export interface DeliveryHealth {
  /** The newest delivery, whatever its state; undefined when there is none. */
  last: WebhookDelivery | undefined;
  /** Finished deliveries (delivered or failed) among the sample. */
  finished: number;
  /** Delivered ones among `finished`. */
  succeeded: number;
}

/**
 * The health of a webhook from its newest deliveries (newest first, as the
 * panel lists them). Waiting, sending and canceled deliveries have no
 * outcome, so the rate counts delivered and failed ones only.
 */
export function deliveryHealth(deliveries: readonly WebhookDelivery[]): DeliveryHealth {
  const sample = deliveries.slice(0, HEALTH_SAMPLE);
  let finished = 0;
  let succeeded = 0;
  for (const delivery of sample) {
    if (delivery.state === "sent") {
      finished += 1;
      succeeded += 1;
    } else if (delivery.state === "failed") {
      finished += 1;
    }
  }
  return { last: sample[0], finished, succeeded };
}

/** The time a delivery last changed: its last attempt, or its creation. */
export function deliveryTime(delivery: WebhookDelivery): string {
  return delivery.last_attempt_at ?? delivery.created_at;
}

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

/**
 * A short relative age ("vor 5 Minuten", "gestern", "vor 7 Tagen") up to 30
 * days; older or future times return undefined and the caller shows the date.
 */
export function relativeAge(locale: string, iso: string, now: number): string | undefined {
  const elapsed = now - new Date(iso).getTime();
  if (Number.isNaN(elapsed) || elapsed < -MINUTE || elapsed >= 30 * DAY) return undefined;
  const format = new Intl.RelativeTimeFormat(locale, { numeric: "auto", style: "long" });
  if (elapsed < MINUTE) return format.format(0, "second");
  if (elapsed < HOUR) return format.format(-Math.floor(elapsed / MINUTE), "minute");
  if (elapsed < DAY) return format.format(-Math.floor(elapsed / HOUR), "hour");
  return format.format(-Math.floor(elapsed / DAY), "day");
}
