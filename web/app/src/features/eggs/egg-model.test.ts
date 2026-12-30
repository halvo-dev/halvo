import { execFileSync } from "node:child_process";
import { describe, expect, it, vi } from "vitest";
import {
  checkVariableValue,
  convertStartup,
  diffVariables,
  emptyDefinition,
  emptyStartup,
  FEATURES,
  fromDraft,
  moveItem,
  pointer,
  shellLine,
  toDraft,
} from "@/features/eggs/egg-model";
import type { EggDefinition, EggVariableRules } from "@/lib/api";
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

/** Every field present, at every level (a union keeps its members). */
type Full<T> = T extends readonly (infer Item)[]
  ? Full<Item>[]
  : T extends object
    ? { [Key in keyof T]-?: Full<Exclude<T[Key], undefined>> }
    : T;

const FULL: Full<EggDefinition> = {
  format: "halvo.egg/v1",
  name: "Every field",
  author: "eggs@example.com",
  description: "One of each.",
  tags: ["steam"],
  features: ["eula", "hytale_oauth"],
  images: [{ label: "Java 21", ref: "ghcr.io/example/java:21", java_major: 21 }],
  startup: [{ label: "Default", argv: ["./start.sh && echo {{var.WORLD}}"] }],
  default_port: 25565,
  stop: { kind: "signal", signal: "SIGABRT", command: null },
  stop_timeout_seconds: 600,
  startup_timeout_seconds: 300,
  started: { substrings: ["Done"], regexes: ["^ready"], strip_ansi: true },
  config_files: [
    {
      path: "{{var.WORLD}}.toml",
      parser: "toml",
      create: false,
      path_template: true,
      edits: [
        {
          key: "servers[0].port",
          value: "$1:{{server.container_port}}",
          type: "string",
          when_current_equals: null,
          when_current_matches: "^(.*):[0-9]+$",
        },
      ],
    },
  ],
  install: {
    image: "ghcr.io/example/installer:debian",
    shell: "bash",
    script: "apt-get update",
    timeout_seconds: 1800,
    rootfs: "writable",
  },
  variables: [
    {
      env_name: "WORLD",
      name: "World",
      description: "",
      default: "world",
      user_access: "write",
      rules: rules({ required: true }),
    },
  ],
  file_denylist: ["*.key"],
  runtime: "jvm",
  startup_mode: "shell",
};

// Task: TASK-0670 AC-01. The type makes the fixture name every feature of the
// contract, so the editor cannot miss a new one unnoticed.
it("offers every feature of the contract", () => {
  const contract: Record<EggDefinition["features"][number], true> = {
    eula: true,
    java_version: true,
    gsl_token: true,
    pid_limit: true,
    steam_disk_space: true,
    hytale_oauth: true,
  };
  expect(FEATURES).toEqual(Object.keys(contract));
});

describe("draft round trip (AC-35: every definition field)", () => {
  it.each([
    ["Paper", makePaperDefinition()],
    ["test server", makeTestEggDefinition()],
    ["empty", emptyDefinition()],
  ])("%s survives toDraft → fromDraft unchanged", (_, definition) => {
    expect(fromDraft(toDraft(definition))).toEqual({ definition });
  });

  // Task: TASK-0595. The type makes the fixture name every field of the
  // contract, so a new optional field cannot get lost on save unnoticed.
  it("keeps every optional field of the contract", () => {
    expect(fromDraft(toDraft(FULL))).toEqual({ definition: FULL });
  });

  // Task: TASK-0595
  it("does not add an optional field the egg does not have", () => {
    const definition = fromDraft(toDraft(makePaperDefinition())).definition;
    expect(definition).toBeDefined();
    expect(Object.keys(definition ?? {})).not.toContain("startup_mode");
    expect(Object.keys(definition ?? {})).not.toContain("runtime");
    expect(Object.keys(definition?.install ?? {})).not.toContain("rootfs");
    expect(Object.keys(definition?.config_files[0] ?? {})).not.toContain("path_template");
    expect(Object.keys(definition?.config_files[0]?.edits[0] ?? {})).not.toContain(
      "when_current_matches",
    );
  });

  // Task: TASK-0595
  it.each([
    ["native", { kind: "native", signal: null, command: null }],
    ["SIGABRT", { kind: "signal", signal: "SIGABRT", command: null }],
    ["SIGKILL", { kind: "signal", signal: "SIGKILL", command: null }],
  ] as const)("keeps the stop method %s", (_, stop) => {
    const definition = makePaperDefinition({ stop });
    expect(fromDraft(toDraft(definition))).toEqual({ definition });
  });

  // Task: TASK-0595
  it("keeps both the startup line and the arguments while the mode is chosen", () => {
    const line = "bash start.sh && echo {{var.SERVER_JARFILE}}";
    const shell = makePaperDefinition({
      startup_mode: "shell",
      startup: [{ label: "Default", argv: [line] }],
    });
    const draft = toDraft(shell);
    // Without a shell nothing splits the line: the admin writes the arguments.
    draft.startup_mode = undefined;
    const argv = fromDraft(draft).definition;
    expect(argv).not.toHaveProperty("startup_mode");
    expect(argv?.startup).toEqual([{ label: "Default", argv: [line] }]);
    draft.startup_mode = "shell";
    expect(fromDraft(draft).definition).toEqual(shell);
  });

  // Task: TASK-0595
  it("reports a startup line with a line break instead of joining it", () => {
    const draft = toDraft(
      makePaperDefinition({
        startup_mode: "shell",
        startup: [{ label: "Default", argv: ["./start.sh"] }],
      }),
    );
    const command = draft.startup[0];
    if (command === undefined) throw new Error("no startup command");
    command.value.line = "./start.sh\n./other.sh";
    expect(fromDraft(draft).problems).toEqual(new Map([["/startup/0/argv/0", "line_break"]]));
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
    edit.value.condition = "equals";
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

describe("startup modes (TASK-0595, SPEC-0002 D63)", () => {
  /**
   * What a POSIX shell makes of `line` after the step of the start scripts that
   * turns {{NAME}} into ${NAME}: they replace every `{{` and every `}}`.
   */
  function words(line: string, env: Record<string, string> = {}): string[] {
    const script = [
      `replaced=$(printf '%s' "$STARTUP" | sed -e 's/{{/\${/g' -e 's/}}/}/g')`,
      `eval "for word in $replaced; do printf '%s\\0' \\"\\$word\\"; done"`,
    ].join("\n");
    const out = execFileSync("/bin/sh", ["-c", script], {
      env: { PATH: "/usr/bin:/bin", ...env, STARTUP: line.replaceAll("{{var.", "{{") },
      encoding: "utf8",
    });
    return out.split("\0").slice(0, -1);
  }

  it.each([
    [["java", "-jar", "server.jar"], "java -jar server.jar"],
    [["./start", "two words", ""], "./start 'two words' ''"],
    [["./start", "it's", "'"], `./start 'it'\\''s' ''\\'''`],
    [["./start", 'say "hi"', "a\\b"], `./start 'say "hi"' 'a\\b'`],
    [["./start", "$HOME", "`id`", "$(id)"], "./start '$HOME' '`id`' '$(id)'"],
    [["./start", "*", "~", "a;b", "a&&b", "#x", "!x"], "./start '*' '~' 'a;b' 'a&&b' '#x' '!x'"],
    [["./start", "--name=x,y:z", "50%"], "./start --name=x,y:z 50%"],
  ])("writes %j as a line with the same words", (argv, line) => {
    expect(shellLine(argv)).toBe(line);
    expect(words(line)).toEqual(argv);
  });

  it("keeps placeholders as they are and their values in one argument", () => {
    const argv = ["./start", "{{var.WORLD}}", '-n={{var.WORLD}} "$x" `y` \\', "it's {{var.WORLD}}"];
    const line = shellLine(argv);
    expect(line).toBe(
      './start "{{var.WORLD}}" "-n={{var.WORLD}} \\"\\$x\\" \\`y\\` \\\\" "it\'s {{var.WORLD}}"',
    );
    const WORLD = "my  world * $HOME `id`";
    expect(words(line, { WORLD })).toEqual([
      "./start",
      WORLD,
      `-n=${WORLD} "$x" \`y\` \\`,
      `it's ${WORLD}`,
    ]);
  });

  // The start scripts replace every pair of braces, also one that is not a placeholder.
  it.each([
    [["./start", '{"a":{"b":1}}'], `./start '{"a":{"b":1}''}'`],
    [["./start", "}}}", "}}}}", "{{", "a{{b"], undefined],
    [["./start", '{"w":{"name":"{{var.WORLD}}"}}'], undefined],
    [["./start", "{{{var.WORLD}}}", "{{var.WORLD}}}}", "}}{{var.WORLD}}{{"], undefined],
  ])("keeps the braces of %j", (argv, line) => {
    const written = shellLine(argv);
    if (line !== undefined) expect(written).toBe(line);
    expect(words(written, { WORLD: "my  world" })).toEqual(
      argv.map((argument) => argument.replaceAll("{{var.WORLD}}", "my  world")),
    );
  });

  it("quotes a first word that the shell would not run as a program", () => {
    expect(shellLine(["a=b", "c=d"])).toBe("'a=b' c=d");
    expect(shellLine(["time", "time"])).toBe("'time' time");
  });

  const command = (argv: string[], line = "") => {
    const item = toDraft({ ...emptyDefinition(), startup: [{ label: "", argv }] }).startup[0];
    if (item === undefined) throw new Error("startup");
    return { ...item.value, line };
  };
  const list = (value: ReturnType<typeof convertStartup>) => value.argv.map((item) => item.value);

  it("never splits a line", () => {
    const [saved] = toDraft({
      ...emptyDefinition(),
      startup_mode: "shell",
      startup: [{ label: "", argv: ["./start a"] }],
    }).startup;
    if (saved === undefined) throw new Error("startup");
    expect(list(convertStartup(saved.value, "argv"))).toEqual(["./start a"]);
    const edited = convertStartup({ ...saved.value, line: "./start a && b" }, "argv");
    expect(list(edited)).toEqual(["./start a && b"]);
    expect(convertStartup(edited, "shell").line).toBe("./start a && b");
    // The same for a command that was added in shell mode.
    expect(list(convertStartup({ ...emptyStartup(), line: "./new b" }, "argv"))).toEqual([
      "./new b",
    ]);
    // A command without anything in it stays empty.
    expect(convertStartup(command([""]), "shell").line).toBe("");
  });

  it("keeps the arguments and the edited line, each for its own mode", () => {
    const shell = convertStartup(command(["./start", "two words"]), "shell");
    expect(shell.line).toBe("./start 'two words'");
    const back = convertStartup({ ...shell, line: "./start a && b" }, "argv");
    expect(list(back)).toEqual(["./start", "two words"]);
    expect(convertStartup(back, "shell").line).toBe("./start a && b");
    // One argument alone is still a list that somebody wrote.
    const single = convertStartup(command(["./start"]), "shell");
    expect(list(convertStartup({ ...single, line: "./start -x" }, "argv"))).toEqual(["./start"]);
    // Arguments that were edited since are written as a new line.
    const [first] = back.argv;
    if (first === undefined) throw new Error("argv");
    expect(convertStartup({ ...back, argv: [first] }, "shell").line).toBe("./start");
  });

  it("leaves the Java runtime out in shell mode, and only there", () => {
    const definition: EggDefinition = {
      ...makePaperDefinition(),
      runtime: "jvm",
      images: [{ label: "Java 21", ref: "example/java:21", java_major: 21 }],
      startup: [{ label: "Default", argv: ["java", "{{JVM_OPTS}}", "-jar", "server.jar"] }],
    };
    const draft = { ...toDraft(definition), startup_mode: "shell" as const };
    const line = (text: string) =>
      draft.startup.map((item) => ({ ...item, value: { ...item.value, line: text } }));
    expect(fromDraft({ ...draft, startup: line('java "{{JVM_OPTS}}"') }).problems).toEqual(
      new Map([["/startup/0/argv/0", "jvm_opts"]]),
    );
    const { runtime: _, ...rest } = definition;
    expect(fromDraft({ ...draft, startup: line("java -jar server.jar") }).definition).toEqual({
      ...rest,
      images: [{ label: "Java 21", ref: "example/java:21" }],
      startup_mode: "shell",
      startup: [{ label: "Default", argv: ["java -jar server.jar"] }],
    });
    expect(fromDraft({ ...draft, startup_mode: undefined }).definition).toEqual(definition);

    // What is left out is not checked either: its field is not shown.
    const images = draft.images.map((item) => ({
      ...item,
      value: { ...item.value, java_major: "21a" },
    }));
    expect(
      fromDraft({ ...draft, images, startup: line("java -jar server.jar") }).problems,
    ).toBeUndefined();
    expect(fromDraft({ ...draft, images, startup_mode: undefined }).problems).toEqual(
      new Map([["/images/0/java_major", "integer"]]),
    );
  });
});
