// The editor's working copy of an EggDefinition and the client-side hints that
// mirror SPEC-0002 § Variable semantics. Hints only: the panel validates every
// definition and every value (D5); the UI shows its 422 pointers.
import type { Schemas } from "@/lib/api";

type EggDefinition = Schemas["EggDefinition"];
type EggImage = Schemas["EggImage"];
type EggInstall = Schemas["EggInstall"];
type EggConfigEdit = Schemas["EggConfigEdit"];
type EggConfigFile = Schemas["EggConfigFile"];
type EggFeature = Schemas["EggFeature"];
type EggStopSignal = Schemas["EggStopSignal"];
type EggVariable = Schemas["EggVariable"];
type EggVariableRules = Schemas["EggVariableRules"];

/** One list entry with a stable React key (lists can be reordered). */
export interface Item<T> {
  readonly key: string;
  value: T;
}

let keyCounter = 0;
export function newKey(): string {
  keyCounter += 1;
  return `item-${keyCounter}`;
}

export function keyed<T>(values: readonly T[]): Item<T>[] {
  return values.map((value) => ({ key: newKey(), value }));
}

export function unkeyed<T>(items: readonly Item<T>[]): T[] {
  return items.map((item) => item.value);
}

/** Numbers are edited as text so a cleared field stays cleared; converted on submit. */
export interface DraftRules {
  type: EggVariableRules["type"];
  required: boolean;
  min_length: string;
  max_length: string;
  patterns: Item<string>[];
  minimum: string;
  maximum: string;
  true_value: string;
  false_value: string;
  values: Item<string>[];
}

export interface DraftVariable {
  env_name: string;
  name: string;
  description: string;
  default: string;
  user_access: EggVariable["user_access"];
  rules: DraftRules;
}

export interface DraftImage {
  label: string;
  ref: string;
  java_major: string;
}

export interface DraftStartup {
  label: string;
  argv: Item<string>[];
  /** The one startup line of shell mode; kept beside the arguments while the mode is chosen. */
  line: string;
  /**
   * The arguments and the line that belong together, so switching back and forth
   * loses nothing. `raw`: the arguments are only the line in one piece, not a
   * list that somebody wrote.
   */
  twin?: { argv: readonly string[]; line: string; raw: boolean };
}

export interface DraftEdit {
  key: string;
  value: string;
  type: EggConfigEdit["type"];
  condition: "always" | "equals" | "matches";
  when_current_equals: string;
  when_current_matches: string;
}

export interface DraftConfigFile {
  path: string;
  parser: EggConfigFile["parser"];
  create: boolean;
  path_template: boolean | undefined;
  edits: Item<DraftEdit>[];
}

export interface DraftInstall {
  image: string;
  shell: EggInstall["shell"];
  script: string;
  timeout_seconds: string;
  rootfs: EggInstall["rootfs"];
}

/**
 * Values the egg came with that not every panel version accepts. The editor offers
 * them for this egg only: nothing tells it whether the panel takes them for another.
 */
export interface CarriedValues {
  features: readonly EggFeature[];
  signals: readonly EggStopSignal[];
  nativeStop: boolean;
  /** It came in shell mode already. */
  shell: boolean;
}

export interface EggDraft {
  name: string;
  author: string;
  description: string;
  tags: Item<string>[];
  features: EggDefinition["features"];
  runtime: EggDefinition["runtime"];
  images: Item<DraftImage>[];
  /** Absent means argv (SPEC-0002 D63); written back as it came. */
  startup_mode: EggDefinition["startup_mode"];
  startup: Item<DraftStartup>[];
  default_port: string;
  stopKind: Schemas["EggStop"]["kind"];
  stopSignal: Schemas["EggStopSignal"];
  stopCommand: string;
  stop_timeout_seconds: string;
  startup_timeout_seconds: string;
  substrings: Item<string>[];
  regexes: Item<string>[];
  strip_ansi: boolean;
  config_files: Item<DraftConfigFile>[];
  hasInstall: boolean;
  install: DraftInstall;
  variables: Item<DraftVariable>[];
  file_denylist: Item<string>[];
  readonly carried: CarriedValues;
}

export const FEATURES: readonly EggFeature[] = [
  "eula",
  "java_version",
  "gsl_token",
  "pid_limit",
  "steam_disk_space",
  "hytale_oauth",
];
/** maxItems of EggVariableRules.values in the contract; a Go test compares the two. */
export const MAX_ENUM_VALUES = 256;
export const STOP_SIGNALS: readonly EggStopSignal[] = ["SIGTERM", "SIGINT"];

const numberText = (value: number | null | undefined): string =>
  value === null || value === undefined ? "" : String(value);

export function emptyRules(type: EggVariableRules["type"] = "string"): DraftRules {
  return {
    type,
    required: false,
    min_length: "",
    max_length: "",
    patterns: [],
    minimum: "",
    maximum: "",
    true_value: type === "boolean" ? "1" : "",
    false_value: type === "boolean" ? "0" : "",
    values: [],
  };
}

export function emptyVariable(): DraftVariable {
  return {
    env_name: "",
    name: "",
    description: "",
    default: "",
    user_access: "write",
    rules: emptyRules(),
  };
}

export function emptyEdit(): DraftEdit {
  return {
    key: "",
    value: "",
    type: "auto",
    condition: "always",
    when_current_equals: "",
    when_current_matches: "",
  };
}

export function emptyConfigFile(): DraftConfigFile {
  return {
    path: "",
    parser: "properties",
    create: true,
    path_template: undefined,
    edits: keyed([emptyEdit()]),
  };
}

export function emptyImage(): DraftImage {
  return { label: "", ref: "", java_major: "" };
}

export function emptyStartup(label = ""): DraftStartup {
  return { label, argv: keyed([""]), line: "" };
}

/** Words of a shell that would not be read as a program at the start of a line. */
const SHELL_KEYWORDS: ReadonlySet<string> = new Set([
  ...["if", "then", "else", "elif", "fi", "do", "done", "case", "esac", "while", "until", "for"],
  ...["in", "function", "select", "time", "coproc"],
]);

/**
 * Writes `text` between two `quote`s so that no pair of braces is left in it: the
 * start scripts replace every `{{` and `}}`, not only those of a placeholder.
 */
function splitBraces(text: string, quote: "'" | '"'): string {
  return text.replaceAll(/\{(?=\{)|\}(?=\})/g, `$&${quote}${quote}`);
}

/**
 * One argument as a POSIX shell reads it back. A placeholder stays as it is and
 * always stands in double quotes: single quotes would hide it from the start
 * script, and without quotes a value with blanks would become several arguments.
 */
function shellWord(argument: string, first: boolean): string {
  const parts = argument.split(/(\{\{[^{}]*\}\})/);
  if (parts.length > 1) {
    const written = parts.map((part, index) => {
      if (index % 2 === 1) return part;
      const text = splitBraces(part.replaceAll(/[\\"$`]/g, "\\$&"), '"');
      // A brace right before a placeholder would pair up with its first one.
      return text.endsWith("{") && index < parts.length - 1 ? `${text}""` : text;
    });
    return `"${written.join("")}"`;
  }
  const plain = /^[A-Za-z0-9_@%+=:,./-]+$/.test(argument);
  // At the start, `a=b` sets a variable and a keyword begins a command of the shell.
  const special = first && (argument.includes("=") || SHELL_KEYWORDS.has(argument));
  return plain && !special ? argument : `'${splitBraces(argument.replaceAll("'", "'\\''"), "'")}'`;
}

/** The argument list as one startup line for shell mode. */
export function shellLine(argv: readonly string[]): string {
  // A command that has nothing in it yet.
  if (argv.every((argument) => argument === "")) return "";
  return argv.map((argument, index) => shellWord(argument, index === 0)).join(" ");
}

function sameWords(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((word, index) => word === b[index]);
}

/**
 * Writes a command for the other startup mode. A line is never split: only the admin
 * can. Arguments that somebody wrote stay as they are beside the line, however the line
 * is edited.
 */
export function convertStartup(command: DraftStartup, mode: "argv" | "shell"): DraftStartup {
  const argv = unkeyed(command.argv);
  const { twin, line } = command;
  if (mode === "shell") {
    const same = twin !== undefined && sameWords(twin.argv, argv);
    const next = same ? twin.line : shellLine(argv);
    const raw = same ? twin.raw : argv.every((argument) => argument === "");
    return { ...command, line: next, twin: { argv, line: next, raw } };
  }
  if (twin !== undefined && !twin.raw) return { ...command, twin: { ...twin, line } };
  if (twin?.line === line) return command;
  return { ...command, argv: keyed([line]), twin: { argv: [line], line, raw: true } };
}

/** Whether going back to argument lists gives back at least one that was kept beside its line. */
export function keepsArguments(draft: Pick<EggDraft, "startup">): boolean {
  return draft.startup.some(({ value }) => value.twin?.raw === false);
}

/**
 * The panel takes the Java runtime only with an argument list (D63): a change to
 * shell mode gives it up, together with the Java versions of the images.
 */
export function losesRuntime(draft: EggDraft): boolean {
  return draft.startup_mode === "shell" && draft.runtime === "jvm" && !draft.carried.shell;
}

/** A new, blank definition with the import defaults of § Import translation. */
export function emptyDefinition(): EggDefinition {
  return {
    format: "halvo.egg/v1",
    name: "",
    author: "",
    description: "",
    tags: [],
    features: [],
    images: [{ label: "", ref: "" }],
    startup: [{ label: "Default", argv: [""] }],
    default_port: 25565,
    stop: { kind: "signal", signal: "SIGTERM", command: null },
    stop_timeout_seconds: 30,
    startup_timeout_seconds: 300,
    started: { substrings: [""], regexes: [], strip_ansi: false },
    config_files: [],
    install: null,
    variables: [],
    file_denylist: [],
  };
}

function rulesToDraft(rules: EggVariableRules): DraftRules {
  return {
    type: rules.type,
    required: rules.required,
    min_length: numberText(rules.min_length),
    max_length: numberText(rules.max_length),
    patterns: keyed(rules.patterns),
    minimum: numberText(rules.minimum),
    maximum: numberText(rules.maximum),
    true_value: rules.true_value ?? "",
    false_value: rules.false_value ?? "",
    values: keyed(rules.values),
  };
}

export function toDraft(definition: EggDefinition): EggDraft {
  const shell = definition.startup_mode === "shell";
  const signal = definition.stop.signal;
  return {
    name: definition.name,
    author: definition.author,
    description: definition.description,
    tags: keyed(definition.tags),
    features: [...definition.features],
    runtime: definition.runtime,
    images: keyed(
      definition.images.map((image) => ({
        label: image.label,
        ref: image.ref,
        java_major: numberText(image.java_major),
      })),
    ),
    startup_mode: definition.startup_mode,
    startup: keyed(
      definition.startup.map((command) => ({
        label: command.label,
        argv: keyed(command.argv),
        // Shell mode has exactly one element, the line (SPEC-0002 D63).
        line: shell ? command.argv.join(" ") : "",
        ...(shell
          ? { twin: { argv: [...command.argv], line: command.argv.join(" "), raw: true } }
          : {}),
      })),
    ),
    default_port: String(definition.default_port),
    stopKind: definition.stop.kind,
    stopSignal: definition.stop.signal ?? "SIGTERM",
    stopCommand: definition.stop.command ?? "",
    stop_timeout_seconds: String(definition.stop_timeout_seconds),
    startup_timeout_seconds: String(definition.startup_timeout_seconds),
    substrings: keyed(definition.started.substrings),
    regexes: keyed(definition.started.regexes),
    strip_ansi: definition.started.strip_ansi,
    config_files: keyed(
      definition.config_files.map((file) => ({
        path: file.path,
        parser: file.parser,
        create: file.create,
        path_template: file.path_template,
        edits: keyed(
          file.edits.map((edit) => ({
            key: edit.key,
            value: edit.value,
            type: edit.type,
            condition:
              edit.when_current_equals !== null
                ? "equals"
                : typeof edit.when_current_matches === "string"
                  ? "matches"
                  : "always",
            when_current_equals: edit.when_current_equals ?? "",
            when_current_matches: edit.when_current_matches ?? "",
          })),
        ),
      })),
    ),
    hasInstall: definition.install !== null,
    install:
      definition.install !== null
        ? {
            image: definition.install.image,
            shell: definition.install.shell,
            script: definition.install.script,
            timeout_seconds: String(definition.install.timeout_seconds),
            rootfs: definition.install.rootfs,
          }
        : { image: "", shell: "bash", script: "", timeout_seconds: "1800", rootfs: undefined },
    variables: keyed(
      definition.variables.map((variable) => ({
        env_name: variable.env_name,
        name: variable.name,
        description: variable.description,
        default: variable.default,
        user_access: variable.user_access,
        rules: rulesToDraft(variable.rules),
      })),
    ),
    file_denylist: keyed(definition.file_denylist),
    carried: {
      features: definition.features.filter((feature) => !FEATURES.includes(feature)),
      signals: signal !== null && !STOP_SIGNALS.includes(signal) ? [signal] : [],
      nativeStop: definition.stop.kind === "native",
      shell,
    },
  };
}

function stopFromDraft(draft: EggDraft): EggDefinition["stop"] {
  switch (draft.stopKind) {
    case "signal":
      return { kind: "signal", signal: draft.stopSignal, command: null };
    case "command":
      return { kind: "command", signal: null, command: draft.stopCommand };
    case "native":
      return { kind: "native", signal: null, command: null };
  }
}

/** A client-side problem with one field, by JSON Pointer into the definition. */
export type DraftProblem = "integer" | "required" | "line_break" | "jvm_opts";

const INTEGER = /^-?(0|[1-9][0-9]*)$/;

/**
 * Converts the draft back into a definition. Only text that cannot become a
 * number, a startup line with a line break and one that still asks for the Java
 * options of Halvo are reported here; every other rule is the panel's (422 pointers).
 */
export function fromDraft(
  draft: EggDraft,
):
  | { definition: EggDefinition; problems?: never }
  | { problems: Map<string, DraftProblem>; definition?: never } {
  const problems = new Map<string, DraftProblem>();
  const int = (text: string, pointer: string): number => {
    const trimmed = text.trim();
    if (trimmed === "") {
      problems.set(pointer, "required");
      return 0;
    }
    if (!INTEGER.test(trimmed)) {
      problems.set(pointer, "integer");
      return 0;
    }
    return Number(trimmed);
  };
  const optionalInt = (text: string, pointer: string): number | null =>
    text.trim() === "" ? null : int(text, pointer);

  const shell = draft.startup_mode === "shell";
  if (shell) {
    for (const [index, { value }] of draft.startup.entries()) {
      const field = `/startup/${index}/argv/0`;
      if (/[\r\n]/.test(value.line)) problems.set(field, "line_break");
      else if (value.line.includes("{{JVM_OPTS}}")) problems.set(field, "jvm_opts");
    }
  }
  const withoutRuntime = losesRuntime(draft);

  const variables = draft.variables.map(({ value: variable }, index): EggVariable => {
    const base = `/variables/${index}/rules`;
    const rules = variable.rules;
    const type = rules.type;
    // Fields that do not belong to the type are null or empty (§ Egg validation rules 5).
    return {
      env_name: variable.env_name,
      name: variable.name,
      description: variable.description,
      default: variable.default,
      user_access: variable.user_access,
      rules: {
        type,
        required: rules.required,
        min_length: type === "string" ? optionalInt(rules.min_length, `${base}/min_length`) : null,
        max_length: type === "string" ? optionalInt(rules.max_length, `${base}/max_length`) : null,
        patterns: type === "string" ? unkeyed(rules.patterns) : [],
        minimum: type === "integer" ? optionalInt(rules.minimum, `${base}/minimum`) : null,
        maximum: type === "integer" ? optionalInt(rules.maximum, `${base}/maximum`) : null,
        true_value: type === "boolean" ? rules.true_value : null,
        false_value: type === "boolean" ? rules.false_value : null,
        values: type === "enum" ? unkeyed(rules.values) : [],
      },
    };
  });

  // An optional field of the contract is written only when the egg has it: a panel that
  // does not know the field refuses the whole egg.
  const definition: EggDefinition = {
    format: "halvo.egg/v1",
    name: draft.name,
    author: draft.author,
    description: draft.description,
    tags: unkeyed(draft.tags),
    features: [...draft.features],
    ...(draft.runtime !== undefined && !withoutRuntime ? { runtime: draft.runtime } : {}),
    images: draft.images.map(({ value: image }, index): EggImage => {
      // Only the Java runtime may have it; what is left out is not checked either.
      const javaMajor = withoutRuntime
        ? null
        : optionalInt(image.java_major, `/images/${index}/java_major`);
      return {
        label: image.label,
        ref: image.ref,
        ...(javaMajor !== null ? { java_major: javaMajor } : {}),
      };
    }),
    ...(draft.startup_mode !== undefined ? { startup_mode: draft.startup_mode } : {}),
    startup: draft.startup.map(({ value }) => ({
      label: value.label,
      argv: shell ? [value.line] : unkeyed(value.argv),
    })),
    default_port: int(draft.default_port, "/default_port"),
    stop: stopFromDraft(draft),
    stop_timeout_seconds: int(draft.stop_timeout_seconds, "/stop_timeout_seconds"),
    startup_timeout_seconds: int(draft.startup_timeout_seconds, "/startup_timeout_seconds"),
    started: {
      substrings: unkeyed(draft.substrings),
      regexes: unkeyed(draft.regexes),
      strip_ansi: draft.strip_ansi,
    },
    config_files: draft.config_files.map(({ value: file }) => ({
      path: file.path,
      parser: file.parser,
      create: file.create,
      ...(file.path_template !== undefined ? { path_template: file.path_template } : {}),
      edits: file.edits.map(({ value: edit }) => ({
        key: edit.key,
        value: edit.value,
        type: edit.type,
        when_current_equals: edit.condition === "equals" ? edit.when_current_equals : null,
        ...(edit.condition === "matches"
          ? { when_current_matches: edit.when_current_matches }
          : {}),
      })),
    })),
    install: draft.hasInstall
      ? {
          image: draft.install.image,
          shell: draft.install.shell,
          script: draft.install.script,
          timeout_seconds: int(draft.install.timeout_seconds, "/install/timeout_seconds"),
          ...(draft.install.rootfs !== undefined ? { rootfs: draft.install.rootfs } : {}),
        }
      : null,
    variables,
    file_denylist: unkeyed(draft.file_denylist),
  };
  return problems.size > 0 ? { problems } : { definition };
}

/** Moves the entry at `from` to `to` (both in range). */
export function moveItem<T>(items: readonly T[], from: number, to: number): T[] {
  const next = [...items];
  const [moved] = next.splice(from, 1);
  if (moved !== undefined) next.splice(to, 0, moved);
  return next;
}

/** RFC 6901 pointer segments are escaped with ~0 and ~1. */
export function pointer(...segments: (string | number)[]): string {
  return segments
    .map((segment) => `/${String(segment).replaceAll("~", "~0").replaceAll("/", "~1")}`)
    .join("");
}

// ---------------------------------------------------------------------------
// Variable values (§ Variable semantics), client hints for server creation.
// Hints cover length, numbers, literals and enum values; patterns only the panel checks.

export type ValueProblem =
  | { kind: "required" }
  | { kind: "control" }
  | { kind: "too_large" }
  | { kind: "too_short"; min: number }
  | { kind: "too_long"; max: number }
  | { kind: "integer" }
  | { kind: "below"; min: number }
  | { kind: "above"; max: number }
  | { kind: "boolean" }
  | { kind: "enum" };

/** U+0000–U+001F and U+007F (D19: values have no control characters). */
function hasControlCharacter(value: string): boolean {
  for (const char of value) {
    const code = char.codePointAt(0) ?? 0;
    if (code <= 0x1f || code === 0x7f) return true;
  }
  return false;
}
const VALUE_MAX_BYTES = 4096;

/** The first rule the value breaks, or undefined (hints; the panel decides). */
export function checkVariableValue(
  rules: EggVariableRules,
  value: string,
): ValueProblem | undefined {
  if (hasControlCharacter(value)) return { kind: "control" };
  if (new TextEncoder().encode(value).length > VALUE_MAX_BYTES) return { kind: "too_large" };
  if (value === "") {
    if (rules.type === "enum" && rules.values.includes("")) return undefined;
    return rules.required ? { kind: "required" } : undefined;
  }
  switch (rules.type) {
    case "string": {
      const length = [...value].length;
      if (rules.min_length !== null && length < rules.min_length) {
        return { kind: "too_short", min: rules.min_length };
      }
      if (rules.max_length !== null && length > rules.max_length) {
        return { kind: "too_long", max: rules.max_length };
      }
      // Patterns are never executed in the browser: an imported RE2 pattern can
      // backtrack catastrophically in a JavaScript RegExp and freeze the page. They are
      // shown as a hint; the panel checks them and answers 422 with the field's pointer.
      return undefined;
    }
    case "integer": {
      if (!INTEGER.test(value)) return { kind: "integer" };
      const number = Number(value);
      if (rules.minimum !== null && number < rules.minimum) {
        return { kind: "below", min: rules.minimum };
      }
      if (rules.maximum !== null && number > rules.maximum) {
        return { kind: "above", max: rules.maximum };
      }
      return undefined;
    }
    case "boolean":
      return value === rules.true_value || value === rules.false_value
        ? undefined
        : { kind: "boolean" };
    case "enum":
      return rules.values.includes(value) ? undefined : { kind: "enum" };
  }
}

// ---------------------------------------------------------------------------
// Update previews: what a confirm changes in the egg's variables (T-L04).

export interface VariableChange {
  env_name: string;
  before: EggVariable;
  after: EggVariable;
  fields: ("name" | "description" | "default" | "user_access" | "rules")[];
}

export interface VariableDiff {
  added: EggVariable[];
  removed: EggVariable[];
  changed: VariableChange[];
}

export function diffVariables(
  before: readonly EggVariable[],
  after: readonly EggVariable[],
): VariableDiff {
  const old = new Map(before.map((variable) => [variable.env_name, variable]));
  const next = new Map(after.map((variable) => [variable.env_name, variable]));
  const changed: VariableChange[] = [];
  for (const variable of after) {
    const previous = old.get(variable.env_name);
    if (previous === undefined) continue;
    const fields: VariableChange["fields"] = [];
    if (previous.name !== variable.name) fields.push("name");
    if (previous.description !== variable.description) fields.push("description");
    if (previous.default !== variable.default) fields.push("default");
    if (previous.user_access !== variable.user_access) fields.push("user_access");
    if (JSON.stringify(previous.rules) !== JSON.stringify(variable.rules)) fields.push("rules");
    if (fields.length > 0) {
      changed.push({ env_name: variable.env_name, before: previous, after: variable, fields });
    }
  }
  return {
    added: after.filter((variable) => !old.has(variable.env_name)),
    removed: before.filter((variable) => !next.has(variable.env_name)),
    changed,
  };
}
