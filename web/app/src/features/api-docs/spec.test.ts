// TASK-0591 (AC-02): the logic of the API documentation page, against the
// document the panel ships.
import { problems } from "@halvo/api-client";
import { permissions } from "@halvo/permissions";
import { beforeAll, describe, expect, it } from "vitest";
import { parseApiDocsSearch } from "@/features/api-docs/api-docs-search";
import {
  type ApiDocument,
  curlExample,
  fieldsOf,
  listOperations,
  loadApiDocument,
  matches,
  type Operation,
  resolve,
  sample,
  shapesOf,
  typeText,
} from "@/features/api-docs/spec";

let document: ApiDocument;
let operations: Operation[];
const ORIGIN = "https://panel.example.com";

beforeAll(async () => {
  ({ document } = await loadApiDocument());
  operations = listOperations(document);
});

function operation(id: string): Operation {
  const found = operations.find((candidate) => candidate.id === id);
  if (found === undefined) throw new Error(`no operation ${id}`);
  return found;
}

// Task: TASK-0591 AC-02
describe("the operations of the shipped document", () => {
  it("have an area, known permissions and known errors", () => {
    expect(operations.length).toBeGreaterThan(200);
    for (const entry of operations) {
      expect(entry.area, `${entry.path} needs an area in spec.ts`).not.toBe("other");
      const needed = [
        entry.permission,
        entry.byField?.present,
        ...Object.values(entry.byField?.values ?? {}),
      ].filter((key) => key !== undefined);
      for (const key of needed) expect(permissions, entry.id).toHaveProperty([key]);
      expect(entry.errors.length).toBeGreaterThan(0);
      for (const code of entry.errors) expect(problems, entry.id).toHaveProperty([code]);
      expect(entry.answers.length, entry.id).toBeGreaterThan(0);
    }
  });

  it("all have an example without anything that could be a real key", () => {
    for (const entry of operations) {
      const example = curlExample(document, entry, ORIGIN);
      expect(example).toContain(
        `Authorization: Bearer ${entry.surface === "client" ? "halvo_k_…" : "halvo_a_…"}"`,
      );
      expect(example, entry.id).not.toMatch(/halvo_[ka]_[A-Za-z0-9]/);
      // Braces in an address are a pattern for curl.
      expect(example.split("\n").at(-1), entry.id).not.toMatch(/[{}]/);
      expect(example, entry.id).not.toContain("undefined");
    }
  });
});

// Task: TASK-0591 AC-02
describe("the curl example", () => {
  it("names the address, the method and only what must be sent", () => {
    expect(curlExample(document, operation("powerServer"), ORIGIN)).toBe(
      [
        "curl -X POST \\",
        '  -H "Authorization: Bearer halvo_k_…" \\',
        '  -H "Content-Type: application/json" \\',
        "  -d '{",
        '  "action": "start"',
        "}' \\",
        `  "${ORIGIN}/api/client/servers/SERVER_ID/power"`,
      ].join("\n"),
    );
    expect(curlExample(document, operation("listNodes"), ORIGIN)).toBe(
      [
        "curl \\",
        '  -H "Authorization: Bearer halvo_a_…" \\',
        `  "${ORIGIN}/api/application/nodes"`,
      ].join("\n"),
    );
  });

  it("creates a server from an egg on a node, not the test egg nowhere", () => {
    const example = curlExample(document, operation("createServer"), ORIGIN);
    const body = JSON.parse(example.slice(example.indexOf("{"), example.lastIndexOf("}") + 1));
    expect(body).toMatchObject({ egg: "egg_id", egg_id: "EGG_ID", node_id: "NODE_ID" });
    const schema = resolve(document, operation("createServer").body?.schema ?? {}).schema;
    expect(Object.keys(schema.properties ?? {})).toEqual(expect.arrayContaining(Object.keys(body)));
  });

  it("sends a file as a file and has a required query", () => {
    expect(curlExample(document, operation("uploadServerIcon"), ORIGIN)).toContain(
      '--data-binary "@FILE"',
    );
    expect(curlExample(document, operation("getActivitySummary"), ORIGIN)).toContain(
      "?since=2027-01-31T12%3A00%3A00Z",
    );
  });

  it("keeps a quote in a value inside the shell's quotes", () => {
    const quoted: Operation = {
      ...operation("powerServer"),
      body: { type: "application/json", required: true, schema: { const: "it's" } },
    };
    expect(curlExample(document, quoted, ORIGIN)).toContain(`-d '"it'\\''s"'`);
  });
});

// Task: TASK-0591 AC-02
describe("the search", () => {
  it("finds every word in the address, the name, the permission or an error", () => {
    const power = operation("powerServer");
    expect(matches(power, "POST power", [])).toBe(true);
    expect(matches(power, "restart kill", [])).toBe(true);
    expect(matches(power, "server.power.stop", [])).toBe(true);
    expect(matches(power, "node_maintenance", [])).toBe(true);
    // The status of an error or of an answer.
    expect(matches(power, "409", [])).toBe(true);
    expect(matches(power, "202", [])).toBe(true);
    expect(matches(power, "418", [])).toBe(false);
    expect(matches(power, "power backup", [])).toBe(false);
  });

  it("takes only what the page knows from its address", () => {
    expect(
      parseApiDocsSearch({ api: "application", area: "nodes", q: " a ", op: "getNode" }),
    ).toEqual({ api: "application", area: "nodes", q: "a", op: "getNode" });
    expect(parseApiDocsSearch({ api: "client", area: "<b>", q: "  ", op: "../x" })).toEqual({});
    expect(parseApiDocsSearch({ q: 404 })).toEqual({ q: "404" });
    expect(parseApiDocsSearch({ q: true })).toEqual({ q: "true" });
    // The router keeps a raw value unless its key is in the result.
    for (const value of [null, [1], { a: 1 }]) {
      expect(
        Object.entries(parseApiDocsSearch({ api: value, area: value, op: value, q: value })),
      ).toEqual([
        ["api", undefined],
        ["area", undefined],
        ["q", undefined],
        ["op", undefined],
      ]);
    }
  });
});

// Task: TASK-0591 AC-02
describe("the schemas", () => {
  const own: ApiDocument = {
    openapi: "3.1.0",
    paths: {},
    components: {
      parameters: {},
      schemas: {
        Name: { type: "string", description: "A name." },
        Circle: {
          type: "object",
          required: ["next"],
          properties: { next: { $ref: "#/components/schemas/Circle" } },
        },
        Loop: { $ref: "#/components/schemas/Loop" },
      },
    },
  };
  const name = { $ref: "#/components/schemas/Name" };

  it("are described in the words of JSON", () => {
    expect(typeText(own, name)).toBe("string");
    expect(typeText(own, { oneOf: [name, { type: "null" }] })).toBe("string | null");
    expect(typeText(own, { type: ["integer", "null"] })).toBe("integer | null");
    expect(typeText(own, { type: "array", items: name })).toBe("string[]");
    expect(typeText(own, { type: "array", items: { type: ["string", "null"] } })).toBe(
      "(string | null)[]",
    );
    expect(typeText(own, { oneOf: [name, { type: "integer" }] })).toBe("string | integer");
    expect(typeText(own, { const: 3 })).toBe("number");
    expect(typeText(own, {})).toBe("any");
  });

  it("give the fields of an object, also inside a list, and every shape", () => {
    const object = { type: "object", properties: { a: name } };
    expect(fieldsOf(own, { type: "array", items: object })).toEqual(object);
    expect(fieldsOf(own, name)).toBeUndefined();
    expect(shapesOf(own, { oneOf: [object, name, { type: "null" }] })).toHaveLength(2);
    expect(shapesOf(own, { oneOf: [name, { type: "integer" }] })).toEqual([]);
  });

  it("end where a definition goes in circles", () => {
    expect(typeText(own, { $ref: "#/components/schemas/Loop" })).toBe("any");
    expect(
      JSON.stringify(sample(own, { $ref: "#/components/schemas/Circle" })).length,
    ).toBeLessThan(200);
  });
});
