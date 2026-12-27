// TASK-0596 (F2-AO-07, F2-AO-15, F2-AO-16; SPEC-0017 D9 to D11): the daemon
// settings the panel can change, as text of a form and back. An empty input
// means "not set in the panel" (null): the node then uses its own value or its
// default. Early feedback only: the panel checks every value again, and the
// node checks it once more against its host.
import { canonicalIp } from "@/features/allocations/ports";
import type { Schemas } from "@/lib/api";

export type DaemonValues = Schemas["NodeDaemonSettingsValues"];
export type DaemonUpdate = Schemas["NodeDaemonSettingsUpdate"];
export type DaemonRow = Schemas["NodeDaemonSettingRow"];
export type DaemonField = keyof DaemonValues;

export type DaemonGroup = "listeners" | "containers" | "files" | "browser";

export const DAEMON_GROUPS: Record<DaemonGroup, readonly DaemonField[]> = {
  listeners: ["listen", "sftp_listen"],
  containers: [
    "timezone",
    "cpu_burst",
    "installer_memory_mib",
    "log_max_size_mib",
    "log_max_file",
    "log_level",
  ],
  files: ["pull_max_bytes", "pull_timeout_seconds", "search_skip", "disk_check_interval_seconds"],
  browser: ["trusted_proxies", "edge", "extra_origins"],
};

/** Bounds of the number fields in the unit of the input (the download size in MiB). */
export const DAEMON_LIMITS = {
  log_max_size_mib: { min: 1, max: 100, standard: 10 },
  log_max_file: { min: 1, max: 10, standard: 3 },
  installer_memory_mib: { min: 256, max: 16_384, standard: 1024 },
  disk_check_interval_seconds: { min: 10, max: 3600, standard: 60 },
  pull_timeout_seconds: { min: 60, max: 86_400, standard: 3600 },
  pull_max_bytes: { min: 1, max: 1_048_576, standard: 10_240 },
} as const;
export type DaemonNumberField = keyof typeof DAEMON_LIMITS;

export function isNumberField(field: DaemonField): field is DaemonNumberField {
  return Object.hasOwn(DAEMON_LIMITS, field);
}

export const LISTEN_DEFAULT = ":8443";
export const SFTP_LISTEN_DEFAULT = ":2022";
export const SEARCH_SKIP_DEFAULT = ["node_modules", ".git", "cache", "logs"] as const;
export const SEARCH_SKIP_MAX = 32;
export const PROXIES_MAX = 64;
export const ORIGINS_MAX = 16;

const MIB = 1024 * 1024;

/**
 * The letter the node writes behind the number of these fields, in the unit of
 * their label ("20m", "90s"). A size that is no whole MiB comes in bytes instead,
 * without a letter.
 */
const UNIT_LETTERS: Partial<Record<string, "m" | "s">> = {
  log_max_size_mib: "m",
  installer_memory_mib: "m",
  disk_check_interval_seconds: "s",
  pull_timeout_seconds: "s",
} satisfies Partial<Record<DaemonField, "m" | "s">>;

/**
 * A field as the form holds it. `mode` is for the fields with a third state next
 * to "default" and "own value": SFTP off, no skipped directory.
 */
export interface FieldDraft {
  mode: "default" | "own" | "none";
  text: string;
}

const DEFAULT_DRAFT: FieldDraft = { mode: "default", text: "" };

/** Fields with a fixed choice: the default stands for itself, so it is not a choice of its own. */
const CHOICE_DEFAULTS: Partial<Record<DaemonField, DaemonValues[DaemonField]>> = {
  log_level: "info",
  cpu_burst: true,
  edge: "none",
};

/** Fields whose list or value has an explicit "nothing" besides the default. */
export function hasNone(field: DaemonField): boolean {
  return field === "sftp_listen" || field === "search_skip";
}

export function draftOf(field: DaemonField, values: DaemonValues): FieldDraft {
  const value = values[field];
  if (value === null || value === CHOICE_DEFAULTS[field]) return DEFAULT_DRAFT;
  if (hasNone(field) && (value === "" || (Array.isArray(value) && value.length === 0))) {
    return { mode: "none", text: "" };
  }
  if (Array.isArray(value)) return { mode: "own", text: value.join("\n") };
  if (field === "pull_max_bytes") return { mode: "own", text: String(Number(value) / MIB) };
  return { mode: "own", text: String(value) };
}

/**
 * A value in force in the unit of its label. The node reports the download size
 * in bytes; another size in bytes names its own unit, since its label says MiB.
 */
export function shownValue(name: string, value: string): string {
  const [, digits, letter] = /^(\d+)([ms]?)$/.exec(value) ?? [];
  if (digits === undefined) return value;
  if (name === "pull_max_bytes" && letter === "") return String(Number(digits) / MIB);
  const unit = UNIT_LETTERS[name];
  if (unit === undefined) return value;
  if (letter === unit) return digits;
  return unit === "m" && letter === "" ? `${digits} B` : value;
}

export function sameDraft(a: FieldDraft, b: FieldDraft): boolean {
  return effectiveMode(a) === effectiveMode(b) && a.text.trim() === b.text.trim();
}

/** An own value without text is the default. */
function effectiveMode(draft: FieldDraft): FieldDraft["mode"] {
  return draft.mode === "own" && draft.text.trim() === "" ? "default" : draft.mode;
}

export type DaemonProblem =
  | { kind: "listen" }
  | { kind: "port_shared" }
  | { kind: "number"; min: number; max: number }
  | { kind: "timezone" }
  | { kind: "directory"; value: string }
  | { kind: "proxy"; value: string }
  | { kind: "origin"; value: string }
  | { kind: "duplicate"; value: string }
  | { kind: "too_many"; max: number };

type Parsed = { value: DaemonValues[DaemonField] } | { problem: DaemonProblem };

const TIMEZONE = /^[A-Za-z][A-Za-z0-9_+-]*(\/[A-Za-z0-9][A-Za-z0-9_+-]*){0,2}$/;
const ORIGIN = /^https:\/\/[^/\s?#*@,]+$/;

/** ":8443", "203.0.113.5:8443" or "[2001:db8::5]:8443": the port, or undefined. */
export function listenPort(text: string): number | undefined {
  const match = /^(.*):(\d{1,5})$/.exec(text.trim());
  if (match === null) return undefined;
  const [, address = "", port = ""] = match;
  const number = Number(port);
  if (number < 1 || number > 65_535) return undefined;
  if (address === "") return number;
  const inner = address.startsWith("[") && address.endsWith("]") ? address.slice(1, -1) : undefined;
  const ip = canonicalIp(inner ?? address);
  // IPv6 needs its brackets, IPv4 must not have them.
  if (ip === undefined || ip.includes(":") !== (inner !== undefined)) return undefined;
  return number;
}

function isCidr(text: string): boolean {
  const match = /^(.+)\/(\d{1,3})$/.exec(text);
  if (match === null) return false;
  const [, address = "", bits = ""] = match;
  const ip = canonicalIp(address);
  if (ip === undefined) return false;
  const prefix = Number(bits);
  return prefix >= 1 && prefix <= (ip.includes(":") ? 128 : 32);
}

function entriesOf(text: string): string[] {
  return text.split(/[\s,]+/).filter((entry) => entry !== "");
}

function parseList(
  entries: readonly string[],
  max: number,
  check: (entry: string) => DaemonProblem | undefined,
): Parsed {
  const seen = new Set<string>();
  for (const entry of entries) {
    const problem = check(entry);
    if (problem !== undefined) return { problem };
    if (seen.has(entry)) return { problem: { kind: "duplicate", value: entry } };
    seen.add(entry);
  }
  if (entries.length > max) return { problem: { kind: "too_many", max } };
  return { value: [...entries] };
}

/** The value a draft stands for, or what is wrong with it. */
export function parseDraft(field: DaemonField, draft: FieldDraft): Parsed {
  const mode = effectiveMode(draft);
  if (mode === "default") return { value: null };
  if (mode === "none") return { value: field === "search_skip" ? [] : "" };
  const text = draft.text.trim();
  if (isNumberField(field)) {
    const { min, max } = DAEMON_LIMITS[field];
    const number = Number(text);
    if (!/^\d+$/.test(text) || number < min || number > max) {
      return { problem: { kind: "number", min, max } };
    }
    return { value: field === "pull_max_bytes" ? number * MIB : number };
  }
  switch (field) {
    case "listen":
    case "sftp_listen":
      return listenPort(text) === undefined ? { problem: { kind: "listen" } } : { value: text };
    case "timezone":
      return TIMEZONE.test(text) ? { value: text } : { problem: { kind: "timezone" } };
    case "cpu_burst":
      return { value: text === "true" };
    case "log_level":
    case "edge":
      return { value: text as DaemonValues["edge"] | DaemonValues["log_level"] };
    case "search_skip":
      // One name per line: a directory name may hold a space.
      return parseList(
        text
          .split(/[\n,]+/)
          .map((entry) => entry.trim())
          .filter((entry) => entry !== ""),
        SEARCH_SKIP_MAX,
        (value) =>
          value.includes("/") || value === "." || value === ".."
            ? { kind: "directory", value }
            : undefined,
      );
    case "trusted_proxies":
      return parseList(entriesOf(text), PROXIES_MAX, (value) =>
        isCidr(value) ? undefined : { kind: "proxy", value },
      );
    case "extra_origins":
      return parseList(entriesOf(text), ORIGINS_MAX, (value) =>
        ORIGIN.test(value) ? undefined : { kind: "origin", value },
      );
  }
}

/** The two listeners need two ports, whatever their addresses are. */
export function sharedPort(listen: FieldDraft, sftp: FieldDraft): boolean {
  if (effectiveMode(sftp) === "none") return false;
  const portOf = (draft: FieldDraft, standard: string) =>
    listenPort(effectiveMode(draft) === "default" ? standard : draft.text);
  const port = portOf(listen, LISTEN_DEFAULT);
  return port !== undefined && port === portOf(sftp, SFTP_LISTEN_DEFAULT);
}

export function rowOf(rows: readonly DaemonRow[], field: string): DaemonRow | undefined {
  return rows.find((row) => row.name === field);
}

/** The value in force of a field the operator set on the node, as a draft. */
export function draftInForce(row: DaemonRow): FieldDraft {
  if (row.value === null) return DEFAULT_DRAFT;
  return row.value === "" ? { mode: "none", text: "" } : { mode: "own", text: row.value };
}

/** A value as the node reports it: lists with commas, a size or a time with its letter. */
export function reportedValue(field: DaemonField, value: DaemonValues[DaemonField]): string {
  return Array.isArray(value) ? value.join(",") : `${value}${UNIT_LETTERS[field] ?? ""}`;
}

/**
 * The fields whose configured value the node does not use, for example after it
 * took a change back. A value nobody set is one of them when the node still uses
 * an earlier value of the panel.
 */
export function notInForce(values: DaemonValues, rows: readonly DaemonRow[]): DaemonField[] {
  return Object.values(DAEMON_GROUPS)
    .flat()
    .filter((field) => {
      const row = rowOf(rows, field);
      if (row === undefined || row.locked || row.value === null) return false;
      const value = values[field];
      return value === null ? row.source === "remote" : reportedValue(field, value) !== row.value;
    });
}

/** A field of these settings (the node may also refuse a field of the other settings). */
export function isDaemonField(name: string): name is DaemonField {
  return Object.values(DAEMON_GROUPS).some((fields) =>
    (fields as readonly string[]).includes(name),
  );
}

/** What the panel shows as the state of the last change. */
export type DaemonState = "pending" | "disconnected" | Schemas["NodeDaemonSettings"]["status"];

/**
 * A node that is gone while a change is pending is a state of its own: the
 * change may have cut it off, and it goes back to its old values after five
 * minutes without the panel.
 */
export function daemonState(
  status: Schemas["NodeDaemonSettings"]["status"],
  online: boolean,
): DaemonState {
  return status === "pending" && !online ? "disconnected" : status;
}
