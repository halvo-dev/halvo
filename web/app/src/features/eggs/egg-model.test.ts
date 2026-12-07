import { describe, expect, it, vi } from "vitest";
import {
  checkVariableValue,
  diffVariables,
  emptyDefinition,
  fromDraft,
  moveItem,
  pointer,
  toDraft,
} from "@/features/eggs/egg-model";
import type { EggVariableRules } from "@/lib/api";
import { makePaperDefinition, makeTestEggDefinition, makeVariable } from "@/mocks/fixtures";

const rules = (overrides: Partial<EggVariableRules>): EggVariableRules => ({
  type: "string",
  required: false,
  min_length: null,
  max_length: null,
  patterns: [],
  minimum: null,
  maximum: null,
  true_value: null,
  false_value: null,
  values: [],
  ...overrides,
});

describe("draft round trip (AC-35: every definition field)", () => {
  it.each([
    ["Paper", makePaperDefinition()],
    ["test server", makeTestEggDefinition()],
    ["empty", emptyDefinition()],
  ])("%s survives toDraft → fromDraft unchanged", (_, definition) => {
    expect(fromDraft(toDraft(definition))).toEqual({ definition });
  });

  // AC: SPEC-0002 AC-35
  it("reports text that cannot become a whole number by pointer", () => {
    const draft = toDraft(makePaperDefinition());
    draft.default_port = "25565.0";
    draft.stop_timeout_seconds = "";
    const variable = draft.variables[1];
    if (variable === undefined) throw new Error("fixture has a second variable");
    variable.value.rules.maximum = "5e2";
    const result = fromDraft(draft);
    expect(result.problems).toEqual(
      new Map([
        ["/default_port", "integer"],
        ["/stop_timeout_seconds", "required"],
        ["/variables/1/rules/maximum", "integer"],
      ]),
    );
  });

  // AC: SPEC-0002 AC-35
  it("nulls the rule fields that do not belong to the type (§ Egg validation rules 5)", () => {
    const draft = toDraft(makeTestEggDefinition());
    draft.variables = toDraft(makePaperDefinition({ variables: [makeVariable()] })).variables;
    const variable = draft.variables[0];
    if (variable === undefined) throw new Error("fixture has a variable");
    variable.value.rules = { ...variable.value.rules, type: "integer", minimum: "1" };
    const result = fromDraft(draft);
    expect(result.definition?.variables[0]?.rules).toEqual(
      rules({ type: "integer", required: true, minimum: 1 }),
    );
  });

  // AC: SPEC-0002 AC-35
  it("keeps a conditional edit's value only while the condition is on", () => {
    const draft = toDraft(makePaperDefinition());
    const edit = draft.config_files[0]?.value.edits[0];
    if (edit === undefined) throw new Error("fixture has an edit");
    edit.value.when_current_equals = "25565";
    expect(fromDraft(draft).definition?.config_files[0]?.edits[0]?.when_current_equals).toBeNull();
    edit.value.conditional = true;
    expect(fromDraft(draft).definition?.config_files[0]?.edits[0]?.when_current_equals).toBe(
      "25565",
    );
  });

  // AC: SPEC-0002 AC-35
  it("an egg without install has install null; toggling keeps the last values", () => {
    const draft = toDraft(makePaperDefinition());
    draft.hasInstall = false;
    expect(fromDraft(draft).definition?.install).toBeNull();
    draft.hasInstall = true;
    expect(fromDraft(draft).definition?.install).toEqual(makePaperDefinition().install);
  });
});

describe("list helpers", () => {
  it("moveItem moves one entry", () => {
    expect(moveItem(["a", "b", "c"], 0, 2)).toEqual(["b", "c", "a"]);
    expect(moveItem(["a", "b", "c"], 2, 1)).toEqual(["a", "c", "b"]);
  });

  it("pointer escapes RFC 6901 segments", () => {
    expect(pointer("config", "a/b~c", 0)).toBe("/config/a~1b~0c/0");
  });
});

describe("variable values (§ Variable semantics, client hints)", () => {
  it.each([
    // value given and non-empty: type and every rule
    [rules({ min_length: 3 }), "ab", { kind: "too_short", min: 3 }],
    [rules({ max_length: 3 }), "abcd", { kind: "too_long", max: 3 }],
    // empty: allowed only when not required; no other rule is checked
    [rules({ required: false, min_length: 5 }), "", undefined],
    [rules({ required: true }), "", { kind: "required" }],
    // integer: canonical decimal within bounds
    [rules({ type: "integer" }), "007", { kind: "integer" }],
    [rules({ type: "integer" }), "1.5", { kind: "integer" }],
    [rules({ type: "integer" }), "-01", { kind: "integer" }],
    [rules({ type: "integer", minimum: 1 }), "0", { kind: "below", min: 1 }],
    [rules({ type: "integer", maximum: 10 }), "11", { kind: "above", max: 10 }],
    [rules({ type: "integer", minimum: -5, maximum: 5 }), "-5", undefined],
    // boolean: exactly one of the two literals
    [
      rules({ type: "boolean", true_value: "true", false_value: "false" }),
      "1",
      { kind: "boolean" },
    ],
    [rules({ type: "boolean", true_value: "1", false_value: "0" }), "0", undefined],
    // enum: exactly one of the values; empty only if listed or optional
    [rules({ type: "enum", values: ["a", "b"] }), "c", { kind: "enum" }],
    [rules({ type: "enum", values: ["a", ""], required: true }), "", undefined],
    [rules({ type: "enum", values: ["a"], required: true }), "", { kind: "required" }],
    // D19: no control characters, at most 4 KiB
    [rules({}), "a\nb", { kind: "control" }],
    [rules({}), "a\u007fb", { kind: "control" }],
    [rules({}), "ü".repeat(2049), { kind: "too_large" }],
    [rules({}), "ü".repeat(2048), undefined],
  ] as const)("%o with %j → %o", (ruleSet, value, expected) => {
    expect(checkVariableValue(ruleSet, value)).toEqual(expected);
  });

  it("never runs an egg's rule patterns in the browser, not even a catastrophic one", () => {
    // (a+)+$ on 40 a's and "!" backtracks for seconds in a JavaScript RegExp and would
    // freeze the page. Patterns are shown only; the panel checks them (422 with pointer).
    const constructed = vi.spyOn(globalThis, "RegExp").mockImplementation(function noRegExp() {
      throw new Error("an egg pattern must not become a RegExp in the browser");
    });
    try {
      const started = performance.now();
      const value = `${"a".repeat(40)}!`;
      expect(checkVariableValue(rules({ patterns: ["(a+)+$"] }), value)).toBeUndefined();
      expect(checkVariableValue(rules({ patterns: ["\\.jar$"] }), "server.zip")).toBeUndefined();
      expect(performance.now() - started).toBeLessThan(50);
      expect(constructed).not.toHaveBeenCalled();
    } finally {
      constructed.mockRestore();
    }
  });
});

describe("diffVariables (update preview)", () => {
  it("lists added, removed and changed variables with the changed fields", () => {
    const keep = makeVariable({ env_name: "KEEP" });
    const before = [
      keep,
      makeVariable({ env_name: "GONE" }),
      makeVariable({ env_name: "EDIT", default: "1" }),
    ];
    const after = [
      keep,
      makeVariable({ env_name: "EDIT", default: "2", user_access: "hidden" }),
      makeVariable({ env_name: "NEW" }),
    ];
    const diff = diffVariables(before, after);
    expect(diff.added.map((v) => v.env_name)).toEqual(["NEW"]);
    expect(diff.removed.map((v) => v.env_name)).toEqual(["GONE"]);
    expect(diff.changed.map((c) => [c.env_name, c.fields])).toEqual([
      ["EDIT", ["default", "user_access"]],
    ]);
  });
});
