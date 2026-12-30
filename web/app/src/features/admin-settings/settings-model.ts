// The instance settings store (SPEC-0008 D20) as the UI sees it: the key
// catalog (type, default, bounds, secret flag, environment variable) comes
// from the generated `settingsCatalog` (contracts/settings.yaml), the current
// value, its source and the lock state from `GET /api/application/settings`.
// Secrets (D11 `mail.password`) are write-only: the panel only says whether a
// value is stored (`has_value`); the UI never receives, caches or stores one.
import { type SettingKey, settingsCatalog } from "@halvo/api-client";
import { type QueryClient, useQuery } from "@tanstack/react-query";
import { api, type Schemas, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

export type { SettingKey };
export type SettingsUpdate = Schemas["SettingsUpdate"]["values"];
export type MailTestResult = Schemas["MailTestResult"];
export type NotificationSettings = Schemas["NotificationSettings"];

export type SettingType = "string" | "int" | "bool" | "enum";

/** One catalog entry with every optional bound made explicit. */
export interface CatalogEntry {
  key: SettingKey;
  type: SettingType;
  default: string | number | boolean;
  secret: boolean;
  env: string;
  min?: number;
  max?: number;
  maxLen?: number;
  values?: readonly string[];
  /** The structure of a string (contracts/settings.yaml); a list has at most `maxItems` entries. */
  format?: string;
  maxItems?: number;
}

function toEntry(entry: (typeof settingsCatalog)[number]): CatalogEntry {
  return {
    key: entry.key,
    type: entry.type,
    default: entry.default,
    secret: entry.secret,
    env: entry.env,
    ...("min" in entry ? { min: entry.min } : {}),
    ...("max" in entry ? { max: entry.max } : {}),
    ...("max_len" in entry ? { maxLen: entry.max_len } : {}),
    ...("values" in entry ? { values: entry.values } : {}),
    ...("format" in entry ? { format: entry.format } : {}),
    ...("max_items" in entry ? { maxItems: entry.max_items } : {}),
  };
}

const CATALOG: ReadonlyMap<SettingKey, CatalogEntry> = new Map(
  settingsCatalog.map((entry) => [entry.key, toEntry(entry)]),
);

export function catalogEntry(key: SettingKey): CatalogEntry {
  const entry = CATALOG.get(key);
  // The keys are typed from the same catalog, so a missing entry is a build bug.
  if (entry === undefined) throw new Error(`setting ${key} is not in the catalog`);
  return entry;
}

export const MAIL_SERVER_KEYS = [
  "mail.host",
  "mail.port",
  "mail.encryption",
  "mail.username",
  "mail.password",
  "mail.from_address",
  "mail.from_name",
  "mail.allow_private_network",
] as const satisfies readonly SettingKey[];

/** Every `mail.notify.*` key of the catalog (D14), in catalog order. */
export const NOTIFY_KEYS: readonly SettingKey[] = settingsCatalog
  .map((entry) => entry.key)
  .filter((key) => key.startsWith("mail.notify."));

export const ACTIVITY_KEYS = [
  "activity.retention_days",
  "activity.show_admin_on_servers",
] as const satisfies readonly SettingKey[];

/** SPEC-0009 D15, D48, D59: the captcha on login, password reset and account setup. */
export const CAPTCHA_KEYS = [
  "auth.captcha",
  "auth.captcha.pow_difficulty",
  "auth.turnstile.site_key",
  "auth.turnstile.secret_key",
] as const satisfies readonly SettingKey[];

export const WEBHOOK_KEYS = [
  "webhooks.retention_days",
  "webhooks.allow_private_network",
] as const satisfies readonly SettingKey[];

export const settingsKeys = {
  all: ["admin", "settings"] as const,
  notifications: (serverId: string) => ["servers", serverId, "notification-settings"] as const,
};

function fetchSettings() {
  return unwrap(api.GET("/api/application/settings"));
}

/**
 * The list as the client returns it. openapi-fetch drops properties typed
 * only `null` from response types, so a secret setting has no `value` here:
 * read values through `currentValue`.
 */
export type SettingsList = Awaited<ReturnType<typeof fetchSettings>>;
export type Setting = SettingsList["data"][number];

/** Puts the answer of a save into the cached settings. */
export async function storeSettings(queryClient: QueryClient, saved: SettingsList) {
  const query = { queryKey: settingsKeys.all, exact: true };
  const reading = queryClient.isFetching(query) > 0;
  // An answer from before the save must not undo it here.
  await queryClient.cancelQueries(query);
  queryClient.setQueryData<SettingsList>(settingsKeys.all, saved);
  // The cancelled read may have carried another change: ask again.
  if (reading) void queryClient.invalidateQueries(query);
}

/** The current value of a non-secret key; `null` for a secret (never sent, D11). */
export function currentValue(setting: Setting | undefined): string | number | boolean | null {
  if (setting === undefined || !("value" in setting)) return null;
  return setting.value;
}

export function useInstanceSettings(enabled: boolean) {
  return useQuery({
    queryKey: settingsKeys.all,
    queryFn: fetchSettings,
    enabled,
    retry: false,
  });
}

export function findSetting(list: SettingsList, key: SettingKey): Setting | undefined {
  return list.data.find((setting) => setting.key === key);
}

/** What each mail transport needs besides a sender address (internal/panel/mail, Config.Configured). */
const TRANSPORT_NEEDS: Readonly<Record<string, readonly SettingKey[]>> = {
  smtp: ["mail.host"],
  mailgun: ["mail.mailgun_domain", "mail.mailgun_api_key"],
  postmark: ["mail.postmark_token"],
  mandrill: ["mail.mandrill_api_key"],
  sendmail: [],
  log: [],
};

/** The saved way mails go out. */
export function savedTransport(settings: SettingsList): string {
  return String(currentValue(findSetting(settings, "mail.transport")) ?? "smtp");
}

/**
 * The settings the saved mail transport still needs before the panel sends any
 * mail. A key the panel did not list is not reported: nobody could fill it in.
 */
export function missingMailKeys(settings: SettingsList): SettingKey[] {
  const needed = TRANSPORT_NEEDS[savedTransport(settings)] ?? [];
  return [...needed, "mail.from_address" as const].filter((key) => {
    const setting = findSetting(settings, key);
    if (setting === undefined) return false;
    if (catalogEntry(key).secret) return !setting.has_value;
    return String(currentValue(setting) ?? "").trim() === "";
  });
}

/** Whether the saved transport has everything it needs (D11); the same rule as the panel's. */
export function mailConfigured(settings: SettingsList): boolean {
  return missingMailKeys(settings).length === 0;
}

/**
 * Whether this panel can send mail, as far as the caller can see: "unknown"
 * without admin.settings.read, while loading or after a failed read, so a
 * caller only acts on a definite "missing".
 */
export function useMailSetup(): "configured" | "missing" | "unknown" {
  const readable = canPerform(useCurrentUser(), "admin.settings.read");
  const settings = useInstanceSettings(readable);
  if (!readable || settings.data === undefined) return "unknown";
  return mailConfigured(settings.data) ? "configured" : "missing";
}

/**
 * The draft of one key: a value typed into the form (text for string, int
 * and enum fields, a boolean for switches, the new secret for a secret field)
 * or `null`, which clears the database override (D20: back to the default;
 * for a secret: remove the stored value). An absent draft keeps the key.
 */
export type Draft = string | boolean | null;

/**
 * What a non-secret control shows: the draft, the default after a reset, or
 * the current value. A locked key always shows the panel's value: a draft
 * typed before the lock appeared is never shown or sent (409 setting_locked).
 */
export function shownValue(
  entry: CatalogEntry,
  setting: Setting | undefined,
  draft: Draft | undefined,
): string | boolean {
  const effective = setting?.locked === true ? undefined : draft;
  if (effective === null) {
    return entry.type === "bool" ? entry.default === true : String(entry.default);
  }
  if (effective !== undefined) return effective;
  const value = currentValue(setting) ?? entry.default;
  return entry.type === "bool" ? value === true : String(value);
}

/**
 * Whether a draft would change anything on the panel. A locked key never
 * changes, and text is compared as it would be sent (trimmed, as a number),
 * so a trailing space alone is no change.
 */
export function isChange(
  entry: CatalogEntry,
  setting: Setting | undefined,
  draft: Draft | undefined,
): boolean {
  if (draft === undefined || setting?.locked === true) return false;
  if (entry.secret) return draft === null ? setting?.has_value === true : draft !== "";
  if (draft === null) return setting?.source === "database";
  const current = shownValue(entry, setting, undefined);
  if (typeof draft === "boolean") return draft !== current;
  // An invalid draft is a change, so that saving reports the problem.
  if (checkDraft(entry, draft) !== undefined) return true;
  return String(wireValue(entry, draft)) !== String(current);
}

export type ValueProblem = "int" | "length" | "enum" | "control" | "email" | "origins";

/** Control characters (Unicode Cc, U+0000 included per D59), which the panel refuses in every setting string. */
function hasControl(text: string): boolean {
  return /\p{Cc}/u.test(text);
}

/** A label of a DNS name, as the panel accepts it: no underscore, no dot at the end of the name. */
const LABEL = "[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?";
const ORIGIN = new RegExp(
  `^https?://(?:\\[[0-9a-f:]+\\]|(?:${LABEL}\\.)*${LABEL})(?::[1-9][0-9]*)?$`,
);

/** An http or https origin exactly as a browser sends it: no path, no wildcard, no default port. */
function isOrigin(text: string): boolean {
  if (!ORIGIN.test(text)) return false;
  try {
    return new URL(text).origin === text;
  } catch {
    return false;
  }
}

/** Client-side checks from the catalog (the panel checks the same and more, S-01). */
export function checkDraft(entry: CatalogEntry, draft: Draft): ValueProblem | undefined {
  if (draft === null || typeof draft === "boolean") return undefined;
  switch (entry.type) {
    case "int": {
      const text = draft.trim();
      if (!/^\d{1,10}$/.test(text)) return "int";
      const value = Number(text);
      if (entry.min !== undefined && value < entry.min) return "int";
      if (entry.max !== undefined && value > entry.max) return "int";
      return undefined;
    }
    case "enum":
      return entry.values?.includes(draft) === true ? undefined : "enum";
    case "string": {
      if (hasControl(draft)) return "control";
      const value = entry.secret ? draft : draft.trim();
      // max_len counts Unicode code points, as the contract's maxLength does.
      if (entry.maxLen !== undefined && [...value].length > entry.maxLen) return "length";
      if (entry.key === "mail.from_address" && value !== "" && !/^[^\s@]+@[^\s@]+$/.test(value)) {
        return "email";
      }
      if (entry.format === "origin_list" && value !== "") {
        const origins = value.split(",").map((origin) => origin.trim());
        if (origins.length > (entry.maxItems ?? 0) || !origins.every(isOrigin)) return "origins";
      }
      return undefined;
    }
    case "bool":
      return undefined;
  }
}

/** The wire value of a checked draft. */
export function wireValue(entry: CatalogEntry, draft: Draft): string | number | boolean | null {
  if (draft === null || typeof draft === "boolean") return draft;
  if (entry.type === "int") return Number(draft.trim());
  return entry.secret ? draft : draft.trim();
}

/** The key of a 422 field pointer (`/values/<key>`, the request body's shape). */
export function pointerKey(pointer: string, keys: readonly SettingKey[]): SettingKey | undefined {
  return keys.find((key) => pointer === `/values/${key}` || pointer === `/${key}`);
}
