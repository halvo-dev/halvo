// TASK-0692 (SPEC-0014 D78): what downloads from a URL may reach on a node, as
// the page edits it. The panel alone decides whether an address or a port is
// allowed; here a text only becomes the request, and a refusal of the panel
// finds its way back to the entry.
import type { NodeSettings, Schemas } from "@/lib/api";

export type PullEntry = Schemas["PullAllowEntry"];
export type PlainHttpMode = Schemas["PullPlainHttpMode"];

export const PULL_ENTRIES_MAX = 32;
export const PULL_PORTS_MAX = 16;
export const PULL_REDIRECTS_MAX = 10;

/** The contract defaults of the three settings (NodeSettings). */
export const PULL_DEFAULTS = {
  pull_private_allowlist: [] as readonly PullEntry[],
  pull_plain_http: "off",
  pull_max_redirects: 5,
} as const;
export type PullField = keyof typeof PULL_DEFAULTS;

/** One entry while it is edited; `key` stays the same when others are removed. */
export interface EntryDraft {
  key: number;
  host: string;
  /** Port numbers, separated by commas or spaces. */
  ports: string;
}

export type EntryPart = "host" | "ports";
/** The refused parts, by the key of their entry. */
export type EntryErrors = Readonly<Record<number, readonly EntryPart[]>>;

export interface PullDraft {
  plain: PlainHttpMode;
  redirects: string;
  entries: readonly EntryDraft[];
}

export const portsText = (ports: readonly number[]): string => ports.join(", ");

export function pullDraftOf(settings: NodeSettings | undefined): PullDraft {
  return {
    plain: settings?.pull_plain_http ?? PULL_DEFAULTS.pull_plain_http,
    redirects: String(settings?.pull_max_redirects ?? PULL_DEFAULTS.pull_max_redirects),
    entries: (settings?.pull_private_allowlist ?? []).map(({ host, ports }, key) => ({
      key,
      host,
      ports: portsText(ports),
    })),
  };
}

export function sameEntries(a: readonly EntryDraft[], b: readonly EntryDraft[]): boolean {
  return (
    a.length === b.length &&
    a.every((entry, i) => entry.host === b[i]?.host && entry.ports === b[i]?.ports)
  );
}

/** The new list with one more empty entry. */
export function withEntry(entries: readonly EntryDraft[]): EntryDraft[] {
  const key = Math.max(-1, ...entries.map((entry) => entry.key)) + 1;
  return [...entries, { key, host: "", ports: "" }];
}

/** The errors that belong to one of these entries. */
export function errorsOf(errors: EntryErrors, entries: readonly EntryDraft[]): EntryErrors {
  return Object.fromEntries(entries.map(({ key }) => [key, errors[key] ?? []]));
}

/** The port numbers of a text, or undefined when a part of it is no number. */
function portNumbers(text: string): number[] | undefined {
  const parts = text.split(/[\s,;]+/).filter((part) => part !== "");
  return parts.every((part) => /^\d{1,9}$/.test(part)) ? parts.map(Number) : undefined;
}

export interface PullRequest {
  /** The entries to send, without those where nothing was entered. */
  list: PullEntry[];
  /** The key of the entry behind each element of `list`. */
  keys: number[];
  errors: EntryErrors;
}

export function pullRequest(entries: readonly EntryDraft[]): PullRequest {
  const request = { list: [] as PullEntry[], keys: [] as number[] };
  const errors: Record<number, readonly EntryPart[]> = {};
  for (const { key, host: typed, ports: text } of entries) {
    const host = typed.trim();
    if (host === "" && text.trim() === "") continue;
    const ports = portNumbers(text);
    if (ports === undefined) errors[key] = ["ports"];
    request.list.push({ host, ports: ports ?? [] });
    request.keys.push(key);
  }
  return { ...request, errors };
}

/**
 * The entries the panel refused (`/pull_private_allowlist/3/host`), or
 * undefined when a pointer names none of them.
 */
export function refusedEntries(
  pointers: readonly string[],
  keys: readonly number[],
): EntryErrors | undefined {
  const errors: Record<number, readonly EntryPart[]> = {};
  for (const pointer of pointers) {
    const [, field, index, part] = pointer.split("/");
    const key = keys[Number(index)];
    if (field !== "pull_private_allowlist" || key === undefined) return undefined;
    const parts: readonly EntryPart[] =
      part === "host" || part === "ports" ? [part] : ["host", "ports"];
    errors[key] = [...(errors[key] ?? []), ...parts];
  }
  return errors;
}
