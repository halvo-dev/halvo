// TASK-0591 (AC-02): the contract behind the API documentation page, reduced to
// what a key can call (internal/panel/webui/apidocs, written by `task gen`).
// This module reads it: the list of operations, the search, the fields of a
// body and the curl example. It is loaded only when the page is opened.
import { problems } from "@halvo/api-client";
import type { ApiSurface } from "@/features/api-docs/api-docs-search";

export interface Schema {
  $ref?: string;
  type?: string | string[];
  description?: string;
  properties?: Record<string, Schema>;
  required?: string[];
  items?: Schema;
  oneOf?: Schema[];
  allOf?: Schema[];
  additionalProperties?: boolean | Schema;
  enum?: unknown[];
  const?: unknown;
  default?: unknown;
  format?: string;
  pattern?: string;
  minimum?: number;
  maximum?: number;
  minLength?: number;
  maxLength?: number;
  minItems?: number;
  maxItems?: number;
  readOnly?: boolean;
  writeOnly?: boolean;
}

export interface Parameter {
  name: string;
  in: "path" | "query" | "header" | "cookie";
  required?: boolean;
  description?: string;
  schema?: Schema;
}

interface Reference {
  $ref: string;
}

interface Body {
  description?: string;
  required?: boolean;
  content?: Record<string, { schema?: Schema }>;
}

interface RawOperation {
  operationId: string;
  summary: string;
  description?: string;
  parameters?: (Parameter | Reference)[];
  requestBody?: Body;
  responses: Record<string, Body | Reference>;
  "x-halvo-permission"?: string;
  "x-halvo-permission-by-field"?: {
    field: string;
    /** One permission per value of the field. */
    values?: Record<string, string>;
    /** One more permission when the field is sent. */
    present?: string;
  };
  "x-halvo-errors": string[];
}

export interface ApiDocument {
  openapi: string;
  paths: Record<string, Record<string, RawOperation>>;
  components: {
    schemas: Record<string, Schema>;
    parameters: Record<string, Parameter>;
  };
}

export interface Operation {
  id: string;
  surface: ApiSurface;
  area: Area;
  method: string;
  path: string;
  summary: string;
  description: string | undefined;
  parameters: Parameter[];
  body: { type: string; schema: Schema; required: boolean; description?: string } | undefined;
  answers: { status: string; description: string; type?: string; schema?: Schema }[];
  /** The permission the key needs; undefined when any valid key will do. */
  permission: string | undefined;
  byField: RawOperation["x-halvo-permission-by-field"];
  errors: string[];
}

/**
 * The areas of both APIs in the order of the page. The tags of the contract
 * only tell the two APIs apart, so an area follows the address.
 */
export const AREAS = [
  "servers",
  "power",
  "files",
  "databases",
  "schedules",
  "backups",
  "network",
  "startup",
  "mounts",
  "subusers",
  "transfers",
  "nodes",
  "eggs",
  "users",
  "roles",
  "signin",
  "webhooks",
  "activity",
  "settings",
  "system",
  "other",
] as const;
export type Area = (typeof AREAS)[number];

const CLIENT_AREAS: Record<string, Area> = {
  activity: "activity",
  cron: "schedules",
  dashboard: "servers",
  permissions: "subusers",
};
const SERVER_AREAS: Record<string, Area> = {
  activity: "activity",
  allocations: "network",
  backups: "backups",
  command: "power",
  "console-log-token": "power",
  "console-token": "power",
  databases: "databases",
  "files-token": "files",
  icon: "servers",
  "install-log-token": "power",
  mounts: "mounts",
  "notification-settings": "servers",
  power: "power",
  reinstall: "servers",
  resources: "power",
  schedules: "schedules",
  settings: "servers",
  sftp: "files",
  startup: "startup",
  subusers: "subusers",
  webhooks: "webhooks",
};
const ADMIN_AREAS: Record<string, Area> = {
  activity: "activity",
  "backup-repositories": "backups",
  "backup-targets": "backups",
  backups: "backups",
  dashboard: "system",
  "database-hosts": "databases",
  databases: "databases",
  "egg-imports": "eggs",
  "egg-index": "eggs",
  "egg-updates": "eggs",
  eggs: "eggs",
  health: "system",
  "identity-providers": "signin",
  logs: "system",
  mounts: "mounts",
  nodes: "nodes",
  recovery: "backups",
  roles: "roles",
  servers: "servers",
  settings: "settings",
  telemetry: "settings",
  transfers: "transfers",
  updates: "system",
  users: "users",
  webhooks: "webhooks",
};

function pick(areas: Record<string, Area>, key: string | undefined): Area {
  return key !== undefined && Object.hasOwn(areas, key) ? (areas[key] ?? "other") : "other";
}

/** The area of an address, `/api/<api>/<first>/…`. */
export function areaOf(path: string): Area {
  const [, , surface, first, , third] = path.split("/");
  if (surface === "application") return pick(ADMIN_AREAS, first);
  if (first !== "servers") return pick(CLIENT_AREAS, first);
  return third === undefined ? "servers" : pick(SERVER_AREAS, third);
}

/** Loads the document; the bundler gives it a chunk of its own. */
export async function loadApiDocument(): Promise<{ text: string; document: ApiDocument }> {
  const { default: text } = await import(
    "../../../../../internal/panel/webui/apidocs/openapi.json?raw"
  );
  return { text, document: JSON.parse(text) as ApiDocument };
}

function isReference(value: object): value is Reference {
  return "$ref" in value;
}

function refName(ref: string): string {
  return ref.slice(ref.lastIndexOf("/") + 1);
}

function firstContent(body: Body | undefined): { type: string; schema: Schema } | undefined {
  const [type, content] = Object.entries(body?.content ?? {})[0] ?? [];
  return type === undefined ? undefined : { type, schema: content?.schema ?? {} };
}

const METHODS = ["get", "post", "put", "patch", "delete"] as const;

/** Every operation, by API, area, address and method. */
export function listOperations(document: ApiDocument): Operation[] {
  const out: Operation[] = [];
  for (const [path, item] of Object.entries(document.paths)) {
    for (const method of METHODS) {
      const raw = item[method];
      if (raw === undefined) continue;
      const body = firstContent(raw.requestBody);
      const description = raw.requestBody?.description;
      const permission = raw["x-halvo-permission"];
      out.push({
        id: raw.operationId,
        surface: path.startsWith("/api/application/") ? "application" : "client",
        area: areaOf(path),
        method: method.toUpperCase(),
        path,
        summary: raw.summary,
        description: raw.description,
        parameters: (raw.parameters ?? []).flatMap((parameter) => {
          if (!isReference(parameter)) return [parameter];
          const found = document.components.parameters[refName(parameter.$ref)];
          return found === undefined ? [] : [found];
        }),
        body:
          body === undefined
            ? undefined
            : {
                ...body,
                required: raw.requestBody?.required === true,
                ...(description !== undefined ? { description } : {}),
              },
        // "default" is the problem document of every error, which has its own list.
        answers: Object.entries(raw.responses).flatMap(([status, answer]) =>
          isReference(answer)
            ? []
            : [{ status, description: answer.description ?? "", ...firstContent(answer) }],
        ),
        permission: permission === "none" ? undefined : permission,
        byField: raw["x-halvo-permission-by-field"],
        errors: raw["x-halvo-errors"],
      });
    }
  }
  const order = (operation: Operation) => AREAS.indexOf(operation.area);
  return out.sort(
    (a, b) =>
      order(a) - order(b) ||
      a.path.localeCompare(b.path, "en") ||
      METHODS.findIndex((m) => m.toUpperCase() === a.method) -
        METHODS.findIndex((m) => m.toUpperCase() === b.method),
  );
}

/** The permissions of a key an operation can ask for. */
export function permissionsOf({ permission, byField }: Operation): string[] {
  return [permission, ...Object.values(byField?.values ?? {}), byField?.present].filter(
    (key) => key !== undefined,
  );
}

const statusOf = (code: string) =>
  Object.hasOwn(problems, code) ? String(problems[code as keyof typeof problems].status) : "";

/** Whether every word of `query` is in the operation or in one of `more`. */
export function matches(operation: Operation, query: string, more: readonly string[]): boolean {
  const text = [
    `${operation.method} ${operation.path}`,
    operation.id,
    operation.summary,
    ...permissionsOf(operation),
    ...operation.answers.map(({ status }) => status),
    ...operation.errors.flatMap((code) => [code, statusOf(code)]),
    ...more,
  ]
    .join("\n")
    .toLowerCase();
  return query
    .toLowerCase()
    .split(/\s+/)
    .every((word) => text.includes(word));
}

export interface Resolved {
  schema: Schema;
  /** The value may be null instead. */
  nullable: boolean;
  /** More than one shape is possible; `schema` is then the wrapper. */
  shapes: Schema[];
}

const isNull = (schema: Schema) => schema.type === "null";

/** Follows references and unwraps "this or null"; the outer description wins. */
export function resolve(document: ApiDocument, input: Schema): Resolved {
  let schema = input;
  let nullable = false;
  let description = input.description;
  // The contract nests a few levels at most; the bound stops a circle.
  for (let step = 0; step < 16; step += 1) {
    let next: Schema | undefined;
    if (schema.$ref !== undefined) {
      next = document.components.schemas[refName(schema.$ref)];
    } else if (schema.allOf?.length === 1) {
      next = schema.allOf[0];
    } else if (schema.oneOf !== undefined && schema.properties === undefined) {
      const rest = schema.oneOf.filter((shape) => !isNull(shape));
      nullable ||= rest.length < schema.oneOf.length;
      if (rest.length !== 1) return { schema, nullable, shapes: rest };
      next = rest[0];
    }
    if (next === undefined) break;
    schema = next;
    description ??= next.description;
  }
  if (Array.isArray(schema.type)) {
    nullable ||= schema.type.includes("null");
    const types = schema.type.filter((type) => type !== "null");
    schema = { ...schema, type: types.length === 1 ? (types[0] ?? "null") : types };
  }
  if (description !== schema.description && description !== undefined) {
    schema = { ...schema, description };
  }
  return { schema, nullable, shapes: [] };
}

/** The type of a value in the words of JSON: `string | null`, `object[]`. */
export function typeText(document: ApiDocument, input: Schema): string {
  const { schema, nullable, shapes } = resolve(document, input);
  let text: string;
  if (shapes.length > 0) {
    text = [...new Set(shapes.map((shape) => typeText(document, shape)))].join(" | ");
  } else if (schema.type === "array") {
    const items = typeText(document, schema.items ?? {});
    text = items.includes(" ") ? `(${items})[]` : `${items}[]`;
  } else if (Array.isArray(schema.type)) {
    text = schema.type.join(" | ");
  } else if (schema.type !== undefined) {
    text = schema.type;
  } else if (schema.properties !== undefined) {
    text = "object";
  } else {
    const value = schema.const ?? schema.enum?.[0];
    text = value === undefined || value === null ? "any" : typeof value;
  }
  return nullable && !text.includes("null") ? `${text} | null` : text;
}

/** The object whose fields a value has: its own, or those of the array's entries. */
export function fieldsOf(document: ApiDocument, input: Schema): Schema | undefined {
  const { schema } = resolve(document, input);
  if (schema.type === "array") return fieldsOf(document, schema.items ?? {});
  return Object.keys(schema.properties ?? {}).length > 0 ? schema : undefined;
}

/** What every entry of an array, or every value of a map, is. */
export function innerOf(
  document: ApiDocument,
  input: Schema,
): { kind: "entry" | "value"; schema: Schema } | undefined {
  const { schema } = resolve(document, input);
  if (schema.type === "array" && schema.items !== undefined) {
    return { kind: "entry", schema: schema.items };
  }
  const values = schema.additionalProperties;
  return typeof values === "object" ? { kind: "value", schema: values } : undefined;
}

/** The shapes of a value, or of an array's entries, when it can have several. */
export function shapesOf(document: ApiDocument, input: Schema): Schema[] {
  const { schema, shapes } = resolve(document, input);
  if (schema.type === "array") return shapesOf(document, schema.items ?? {});
  return shapes.some((shape) => fieldsOf(document, shape) !== undefined) ? shapes : [];
}

/** `^srv_[0-9a-z]{26}$` is an ID of the panel: its prefix is a readable sample. */
const ID_PATTERN = /^\^([a-z]{2,5}_)\[/;

function sampleString(schema: Schema): string {
  const id = ID_PATTERN.exec(schema.pattern ?? "")?.[1];
  if (id !== undefined) return `${id}…`;
  if (schema.pattern?.startsWith("^https://")) return "https://example.com/";
  switch (schema.format) {
    case "date-time":
      return "2027-01-31T12:00:00Z";
    case "date":
      return "2027-01-31";
    case "uri":
      return "https://example.com/";
    case "email":
      return "name@example.com";
    case "ip":
    case "ipv4":
      return "192.0.2.10";
    default:
      return "…";
  }
}

/** A value of the schema with only what must be sent, for the example. */
export function sample(document: ApiDocument, input: Schema, depth = 0): unknown {
  const { schema, shapes } = resolve(document, input);
  if (shapes.length > 0) return sample(document, shapes[0] ?? {}, depth + 1);
  if (schema.const !== undefined) return schema.const;
  if (schema.enum !== undefined) return schema.enum[0];
  if (schema.default !== undefined && schema.default !== null) return schema.default;
  const type = Array.isArray(schema.type) ? schema.type[0] : schema.type;
  switch (type) {
    case "string":
      return sampleString(schema);
    case "integer":
    case "number":
      return Math.max(schema.minimum ?? 1, Math.min(1, schema.maximum ?? 1));
    case "boolean":
      return true;
    case "array":
      return depth > 6 ? [] : [sample(document, schema.items ?? {}, depth + 1)];
    default: {
      const properties = Object.entries(schema.properties ?? {}).filter(
        ([, property]) => property.readOnly !== true,
      );
      const needed = properties.filter(([name]) => schema.required?.includes(name));
      // Nothing is required, but an empty change is no example.
      const shown = needed.length > 0 ? needed : properties.slice(0, 1);
      if (depth > 6) return {};
      return Object.fromEntries(
        shown.map(([name, property]) => [
          name,
          // A field that must be sent but may be null is off by default: a value
          // often excludes another field.
          needed.length > 0 && resolve(document, property).nullable
            ? null
            : sample(document, property, depth + 1),
        ]),
      );
    }
  }
}

/** `{server_id}` as a word to replace: braces mean something else to curl. */
const placeholder = (name: string) => name.toUpperCase().replaceAll("-", "_");

const JSON_TYPE = /[/+]json$/;

/** The smallest egg the panel accepts, with the usual console command to stop. */
const EXAMPLE_EGG = {
  format: "halvo.egg/v1",
  name: "…",
  author: "…",
  description: "…",
  tags: [],
  features: [],
  images: [{ label: "…", ref: "…" }],
  startup: [{ label: "…", argv: ["…"] }],
  default_port: 25565,
  stop: { kind: "command", signal: null, command: "stop" },
  stop_timeout_seconds: 30,
  startup_timeout_seconds: 120,
  started: { substrings: ["…"], regexes: [], strip_ansi: true },
  config_files: [],
  install: null,
  variables: [],
  file_denylist: [],
};

/**
 * Values a request needs although its schema only says so in a description,
 * or not at all; undefined takes a field out. spec-examples.test.ts holds the
 * rules behind them.
 */
const EXAMPLE_VALUES: Record<string, Record<string, unknown>> = {
  bulkDeleteNodeAllocations: { ids: ["alloc_…"] },
  createBackupTarget: { root: "/srv/halvo-backups/DIRECTORY" },
  createEgg: { definition: EXAMPLE_EGG },
  createEggImport: { source_kind: "url", url: "https://example.com/egg.json" },
  createServer: { egg: "egg_id", egg_id: "EGG_ID", node_id: "NODE_ID" },
  updateAdminServerStartup: { image_label: "…" },
  updateBackupTarget: { allow_private_network: undefined, name: "…" },
  updateEgg: { definition: EXAMPLE_EGG },
  // Private networks need a root session, which a key is not.
  updateIdentityProvider: { allow_private_network: undefined, name: "…" },
  updateNodeSettings: { memory_reserve_mib: 2048 },
  updateServerResources: {
    limits: { memory_mib: 4096, cpu_percent: 200, disk_mib: 10240 },
    confirm_unlimited_cpu_contention: false,
  },
};

/** The JSON body of the example of an operation. */
export function exampleBody(document: ApiDocument, { id, body }: Operation): unknown {
  const values = sample(document, body?.schema ?? {});
  const extra = EXAMPLE_VALUES[id];
  return extra === undefined ? values : Object.assign({}, values, extra);
}

/** One call with curl, with a placeholder for the key and for every ID. */
export function curlExample(document: ApiDocument, operation: Operation, origin: string): string {
  const path = operation.path.replaceAll(/\{([^}]+)\}/g, (_, name: string) => placeholder(name));
  const query = operation.parameters
    .filter((parameter) => parameter.in === "query" && parameter.required === true)
    .map(({ name, schema }) => {
      const value = sample(document, schema ?? {});
      const known = typeof value !== "string" || !value.includes("…");
      return `${name}=${known ? encodeURIComponent(String(value)) : placeholder(name)}`;
    });
  const prefix = operation.surface === "client" ? "halvo_k_" : "halvo_a_";
  const lines = [
    operation.method === "GET" ? "curl" : `curl -X ${operation.method}`,
    `-H "Authorization: Bearer ${prefix}…"`,
  ];
  if (operation.body !== undefined) {
    lines.push(`-H "Content-Type: ${operation.body.type}"`);
    if (JSON_TYPE.test(operation.body.type)) {
      const body = JSON.stringify(exampleBody(document, operation), null, 2);
      lines.push(`-d '${body.replaceAll("'", "'\\''")}'`);
    } else {
      lines.push('--data-binary "@FILE"');
    }
  }
  const type = operation.answers[0]?.type;
  if (type !== undefined && !JSON_TYPE.test(type)) lines.push('-o "FILE"');
  lines.push(`"${origin}${path}${query.length > 0 ? `?${query.join("&")}` : ""}"`);
  return lines.join(" \\\n  ");
}
