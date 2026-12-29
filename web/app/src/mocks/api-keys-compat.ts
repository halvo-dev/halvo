// API keys in the format of another panel in the preview (SPEC-0016 D5 to D7,
// TASK-0614), before the panel answers such keys. `?compat=on` next to `?mock=…`
// shows what the line "compat." of NOT_SHOWN_YET hides on a real panel: the
// settings card and the format choice of the key pages. The choice stays for
// the tab.
import {
  COMPAT_RESOURCES,
  type CompatResource,
  type KeyFormat,
} from "@/features/account/api-key-compat";
import { NOT_SHOWN_YET } from "@/features/admin-settings/settings-groups";
import type { ApiKey } from "@/lib/api";

const STORAGE_KEY = "halvo.mock-compat";
const HIDDEN = "compat.";
const ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789";
const PREFIXES = {
  pterodactyl: { account: "ptlc_", application: "ptla_" },
  pelican: { account: "pacc_", application: "papp_" },
} as const;

function asked(): boolean {
  const params = new URLSearchParams(window.location.search);
  const compat = params.get("compat");
  if (compat !== null || params.get("mock") !== null) return compat === "on";
  try {
    return window.sessionStorage.getItem(STORAGE_KEY) === "on";
  } catch {
    return false;
  }
}

/** Shows what is ready but not shown yet, if the address asks for it. */
export function applyCompatPreview() {
  const on = asked();
  try {
    window.sessionStorage.setItem(STORAGE_KEY, on ? "on" : "off");
  } catch {
    // Mock state is best effort.
  }
  const index = NOT_SHOWN_YET.indexOf(HIDDEN);
  if (on && index >= 0) NOT_SHOWN_YET.splice(index, 1);
}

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
