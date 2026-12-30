// API keys in the format of another panel in the preview (SPEC-0016 D5 to D7,
// TASK-0614): what the panel puts into a new key and which scopes it takes.
import {
  COMPAT_RESOURCES,
  type CompatResource,
  type KeyFormat,
} from "@/features/account/api-key-compat";
import type { ApiKey } from "@/lib/api";

const ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789";
const PREFIXES = {
  pterodactyl: { account: "ptlc_", application: "ptla_" },
  pelican: { account: "pacc_", application: "papp_" },
} as const;

function randomText(length: number): string {
  const bytes = crypto.getRandomValues(new Uint8Array(length));
  return Array.from(bytes, (byte) => ALPHABET[byte % ALPHABET.length]).join("");
}

/** The parts of a new key that depend on its format, as the panel draws them. */
export function compatKeyParts(
  kind: ApiKey["kind"],
  format: Exclude<KeyFormat, "halvo">,
): Pick<ApiKey, "format" | "identifier" | "prefix"> & { secret: string } {
  const identifier = `${PREFIXES[format][kind]}${randomText(11)}`;
  return {
    format,
    identifier,
    prefix: identifier.slice(5, 13),
    secret: `${identifier}${randomText(32)}`,
  };
}

/** Whether the panel takes the scopes of an application key in this format (422 otherwise). */
export function compatScopesAccepted(
  format: Exclude<KeyFormat, "halvo">,
  scopes: readonly string[],
): boolean {
  const resources = (COMPAT_RESOURCES as readonly CompatResource[]).filter(
    (resource) => resource.names[format].length > 0,
  );
  return scopes.every((scope) => {
    const giving = resources.filter(({ read, write }) =>
      [...read, ...write].some((key) => key === scope),
    );
    return giving.some(({ needs }) => needs.every((need) => scopes.includes(need)));
  });
}
