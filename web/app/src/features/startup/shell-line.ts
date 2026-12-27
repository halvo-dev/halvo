// TASK-0597 AC-01 (SPEC-0002 D63 to D67, F2-ER-04): a server's own startup line
// for an egg in shell mode. The checks repeat the daemon's scanner for the
// template location startup_shell, as early feedback only; the panel checks
// the line again. The preview fills in what this page knows and never shows a
// hidden value.
import type { EggVariable, Server } from "@/lib/api";

const MAX_BYTES = 4096;
export const MAX_PLACEHOLDERS = 64;
/** The panel's stand-in for a value it hides (server.effective_startup). */
export const REDACTED = "[redacted]";

/** The keys of a template (contracts/egg-templates): the server's, the node's and var.NAME. */
const KEY =
  /^(?:server\.(?:id|memory_mib|heap_mib|cpu_percent|disk_mib|container_port|ip|bridge_host|primary_ip|primary_port)|node\.gateway_ipv4|var\.[A-Z_][A-Z0-9_]{0,63})$/;

export type LineProblem =
  | { kind: "empty" | "too_long" | "control" | "syntax" | "too_many" }
  | { kind: "unknown_key" | "undeclared"; key: string };

type Token = { text: string } | { key: string };

/** One pass from left to right; undefined for an open, empty or nested placeholder. */
function tokens(line: string): Token[] | undefined {
  const found: Token[] = [];
  let at = 0;
  while (at < line.length) {
    const open = line.indexOf("{{", at);
    if (open !== at) {
      found.push({ text: line.slice(at, open < 0 ? undefined : open) });
      if (open < 0) break;
    }
    const close = line.indexOf("}}", open + 2);
    const key = close < 0 ? "" : line.slice(open + 2, close);
    if (key === "" || key.includes("{{")) return undefined;
    found.push({ key });
    at = close + 2;
  }
  return found;
}

/** A control character other than the tab. */
function isControl(char: string): boolean {
  return char !== "\t" && (char < " " || char === "\u007f");
}

/** Why the panel would refuse `line`; `declared` are the variables of the egg. */
export function lineProblem(line: string, declared: readonly string[]): LineProblem | undefined {
  if (/^[ \t]*$/.test(line)) return { kind: "empty" };
  if (new TextEncoder().encode(line).length > MAX_BYTES) return { kind: "too_long" };
  if ([...line].some(isControl)) return { kind: "control" };
  const parts = tokens(line);
  if (parts === undefined) return { kind: "syntax" };
  let count = 0;
  for (const part of parts) {
    if (!("key" in part)) continue;
    if (!KEY.test(part.key)) return { kind: "unknown_key", key: part.key };
    count += 1;
    if (count > MAX_PLACEHOLDERS) return { kind: "too_many" };
    if (part.key.startsWith("var.") && !declared.includes(part.key.slice(4))) {
      return { kind: "undeclared", key: part.key.slice(4) };
    }
  }
  return undefined;
}

/** What the page knows about a value: the text, a hidden one, or nothing. */
export type KnownValue = { value: string } | "hidden" | undefined;

export type PreviewPart = { kind: "text" | "value" | "hidden" | "open"; text: string };

/** The line with its values; a value nobody knows yet stays a placeholder. */
export function previewLine(line: string, known: (key: string) => KnownValue): PreviewPart[] {
  return (tokens(line) ?? [{ text: line }]).map((part): PreviewPart => {
    if ("text" in part) return { kind: "text", text: part.text };
    const value = known(part.key);
    if (value === undefined) return { kind: "open", text: `{{${part.key}}}` };
    return value === "hidden"
      ? { kind: "hidden", text: REDACTED }
      : { kind: "value", text: value.value };
  });
}

/** The variable part of a preview: hidden and secret values never leave the variable fields. */
export function knownVariable(
  key: string,
  variables: readonly Pick<EggVariable, "env_name" | "user_access">[],
  values: Readonly<Record<string, string | undefined>>,
  secrets: readonly string[],
): KnownValue {
  const name = key.slice("var.".length);
  const variable = variables.find((candidate) => candidate.env_name === name);
  if (variable === undefined) return undefined;
  if (variable.user_access === "hidden" || secrets.includes(name)) return "hidden";
  return { value: values[name] ?? "" };
}

/** The values of `server.*` for an existing server; the rest is known to the node only. */
export function knownServerValue(key: string, server: Server): KnownValue {
  const { limits, primary_allocation: primary } = server;
  const value: string | number | null | undefined = {
    "server.id": server.id,
    "server.memory_mib": limits.memory_mib,
    "server.cpu_percent": limits.cpu_percent,
    "server.disk_mib": limits.disk_mib,
    "server.container_port": server.container_port,
    "server.ip": "0.0.0.0",
    "server.bridge_host": server.id.replaceAll("_", "-"),
    "server.primary_ip": primary?.ip,
    "server.primary_port": primary?.port,
  }[key];
  return value === undefined || value === null ? undefined : { value: String(value) };
}
