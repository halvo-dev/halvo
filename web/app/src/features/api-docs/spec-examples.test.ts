// TASK-0591 (AC-02): the curl examples are requests the panel accepts once the
// placeholders are filled in. Every example is checked against its schema and
// against the rules that the schemas only have in words.
import { describe, expect, it } from "vitest";
import {
  type ApiDocument,
  exampleBody,
  listOperations,
  loadApiDocument,
  type Schema,
} from "@/features/api-docs/spec";

const { document } = await loadApiDocument();
const examples = listOperations(document)
  .filter(({ body }) => body?.type === "application/json")
  .map((operation) => ({
    operation,
    schema: operation.body?.schema ?? {},
    // What the reader copies: undefined fields are gone.
    body: JSON.parse(JSON.stringify(exampleBody(document, operation))) as unknown,
  }));

type Value = Record<string, unknown>;
const set = (value: unknown) => value !== undefined && value !== null;
const count = (value: Value, ...names: string[]) => names.filter((name) => set(value[name])).length;
const size = (value: unknown) => (Array.isArray(value) ? value.length : 0);
const atLeastOne = (value: Value) => Object.keys(value).length > 0;
const nodeIds = (value: Value) => !set(value.container_access) && !set(value.ca_pem);
/** The rule is about a field, and no example has it. */
const without =
  (...names: string[]) =>
  (value: Value) =>
    count(value, ...names) === 0;

/**
 * The rules between fields, by schema. A rule holds for every value of the
 * schema in an example, at any depth.
 */
const RULES: Record<string, (value: Value) => boolean> = {
  AdminStartupUpdate: (v) =>
    count(v, "image_label", "custom_image") < 2 &&
    count(v, "network_mode", "network_name") === 0 &&
    Object.keys(v).length > 1,
  AdminUserPreferencesUpdate: atLeastOne,
  AdminUserUpdate: (v) => atLeastOne(v) && !set(v.email_verified),
  AllocationBulkDeleteRequest: (v) => count(v, "ids", "ip") === 1,
  BackupTargetCreate: (v) =>
    v.kind === "gateway_disk"
      ? /^\/(srv\/halvo-backups|var\/lib\/halvo\/backup-targets)\/[^/]+$/.test(String(v.root))
      : false,
  BackupTargetUpdate: (v) => atLeastOne(v) && !set(v.allow_private_network),
  CrashPolicyOverrides: atLeastOne,
  DatabaseHostCreate: nodeIds,
  DatabaseHostUpdate: (v) => atLeastOne(v) && nodeIds(v),
  EggConfigEdit: (v) => count(v, "when_current_equals", "when_current_matches") < 2,
  EggConfigFile: without("path_template"),
  EggDefinition: without("runtime", "startup_mode"),
  EggImage: without("java_major"),
  EggImportRequest: (v) => count(v, "content", "url") === 1 && set(v[String(v.source_kind)]),
  EggStarted: (v) => size(v.substrings) + size(v.regexes) > 0,
  EggStartupCommand: (v) => size(v.argv) > 0,
  EggStop: (v) =>
    set(v.signal) === (v.kind === "signal") && set(v.command) === (v.kind === "command"),
  IdentityProviderUpdate: (v) =>
    atLeastOne(v) &&
    // A key is refused: these need a root session.
    without(
      "allow_private_network",
      "allowed_algs",
      "azp_required",
      "ca_pem",
      "client_id",
      "create_users",
      "discovery_url",
      "enabled",
      "issuer",
      "link_by_email",
    )(v),
  NodeDaemonSettingsUpdate: (v) =>
    // A key is refused: these need a root session.
    atLeastOne(v) && without("trusted_proxies", "edge", "extra_origins")(v),
  // A key is refused for the address: it needs a root session.
  NodeIdentityUpdate: (v) => atLeastOne(v) && without("public_url")(v),
  NodeSettingsUpdate: (v) => Object.values(v).some(set),
  RoleUpdate: atLeastOne,
  ServerCpuRequest: (v) => set(v.dedicated_cores) === (v.mode === "dedicated"),
  ServerCreateRequest: (v) => count(v, "node_id", "deploy") === 1 && !set(v.from_backup_id),
  ServerDeploy: (v) => count(v, "port_range", "port_ranges") < 2,
  ServerDetailsUpdate: (v) => atLeastOne(v) && count(v, "crash_policy", "crash_overrides") < 2,
  ServerJvmSettings: (v) => v.mode !== "profile" || set(v.profile),
  ServerResourcesUpdate: (v) =>
    count(v, "limits", "cpu", "jvm", "io_weight", "container_settings") > 0,
  TaskPayload: (v) => Object.values(v).filter(set).length === 1,
  TransferCreate: without("take_backup_ids"),
  WebhookHeaderPatch: (v) => v.keep !== true,
};

/** Sentences that sound like a rule and are none for the body of a request. */
const NO_RULE = [
  "halvo:webhook.test is test-only and excluded.",
  "A root admin is created with setAdminUserRoot afterwards.",
  "after_backup builds the export",
  "it stays starting until a started line matches",
  "An absolute https URL without user info in canonical form",
  "The layer is removed after the install",
  "IPv4 only in v1:",
  "100 equals one logical core.",
  "Exclusive CPU pinning still requires free cores.",
  "Queue one start after successful provisioning",
  "Setting or changing requires admin.servers.unlimited",
  "Offset defaults to 0 seconds after previous step",
  "Every listed server must be on another node",
];

/** The part of JSON Schema the contract uses; the first problem, or undefined. */
function problem(schema: Schema, value: unknown, at: string): string | undefined {
  if (schema.$ref !== undefined) {
    const name = schema.$ref.slice(schema.$ref.lastIndexOf("/") + 1);
    const target = document.components.schemas[name];
    if (target === undefined) return `${at}: no schema ${name}`;
    const rule = RULES[name];
    if (rule !== undefined && typeof value === "object" && value !== null && !rule(value as Value))
      return `${at}: breaks the rule of ${name}`;
    return problem(target, value, at);
  }
  for (const part of schema.allOf ?? []) {
    const found = problem(part, value, at);
    if (found !== undefined) return found;
  }
  if (schema.oneOf !== undefined) {
    const found = schema.oneOf.map((shape) => problem(shape, value, at));
    if (!found.includes(undefined)) return found.join("; ");
  }
  if (schema.const !== undefined && value !== schema.const) return `${at}: not the constant`;
  if (schema.enum !== undefined && !schema.enum.includes(value)) return `${at}: no known value`;
  const type =
    value === null
      ? "null"
      : Array.isArray(value)
        ? "array"
        : Number.isInteger(value)
          ? "integer"
          : typeof value;
  const types = schema.type === undefined ? [] : [schema.type].flat();
  if (
    types.length > 0 &&
    !types.includes(type) &&
    !(type === "integer" && types.includes("number"))
  )
    return `${at}: ${type}, not ${types.join(" or ")}`;
  if (
    typeof value === "number" &&
    (value < (schema.minimum ?? value) || value > (schema.maximum ?? value))
  )
    return `${at}: ${value} is out of bounds`;
  if (Array.isArray(value)) {
    if (value.length < (schema.minItems ?? 0)) return `${at}: too few entries`;
    for (const [index, entry] of value.entries()) {
      const found = problem(schema.items ?? {}, entry, `${at}/${index}`);
      if (found !== undefined) return found;
    }
  } else if (typeof value === "object" && value !== null) {
    const missing = schema.required?.find((name) => !Object.hasOwn(value, name));
    if (missing !== undefined) return `${at}: ${missing} is missing`;
    for (const [name, entry] of Object.entries(value)) {
      const known = schema.properties?.[name];
      const others = schema.additionalProperties;
      if (known === undefined && others === false) return `${at}: unknown field ${name}`;
      if (known?.readOnly === true) return `${at}: ${name} is read-only`;
      const found = problem(
        known ?? (typeof others === "object" ? others : {}),
        entry,
        `${at}/${name}`,
      );
      if (found !== undefined) return found;
    }
  }
  return undefined;
}

/** The names of the schemas a body can hold, and their descriptions. */
function wordsOf(own: ApiDocument): Map<string, string[]> {
  const out = new Map<string, string[]>();
  const visit = (node: unknown, name: string) => {
    if (Array.isArray(node)) {
      for (const entry of node) visit(entry, name);
    } else if (typeof node === "object" && node !== null) {
      for (const [key, entry] of Object.entries(node)) {
        if (key === "description" && typeof entry === "string") {
          out.get(name)?.push(...entry.split(/(?<=[.;]) /));
        } else if (key === "$ref" && typeof entry === "string") {
          const target = entry.slice(entry.lastIndexOf("/") + 1);
          if (!out.has(target)) {
            out.set(target, []);
            visit(own.components.schemas[target], target);
          }
        } else {
          visit(entry, name);
        }
      }
    }
  };
  for (const { schema } of examples) visit(schema, "");
  return out;
}

// Task: TASK-0591 AC-02
describe("the example bodies", () => {
  it("cover the requests with a body", () => {
    expect(examples.length).toBeGreaterThan(70);
  });

  it.each(examples)("$operation.id is accepted", ({ schema, body }) => {
    expect(problem(schema, body, "")).toBeUndefined();
  });

  // A new sentence like these needs a decision: a rule above, or no rule.
  it("are checked against every rule the descriptions name", () => {
    const rule =
      /exactly one|at least one|at most one|\brequires\b|required (iff|when)|\bequal|exclu|together|reverse|must be|\bafter\b/i;
    const undecided: string[] = [];
    const words = wordsOf(document);
    for (const [name, sentences] of words) {
      for (const sentence of sentences) {
        if (!rule.test(sentence) || Object.hasOwn(RULES, name)) continue;
        if (!NO_RULE.some((start) => sentence.startsWith(start)))
          undecided.push(`${name}: ${sentence}`);
      }
    }
    expect(undecided).toEqual([]);
    for (const name of Object.keys(RULES)) expect([...words.keys()]).toContain(name);
    for (const start of NO_RULE) {
      expect(
        [...words.values()].flat().some((sentence) => sentence.startsWith(start)),
        start,
      ).toBe(true);
    }
  });
});
