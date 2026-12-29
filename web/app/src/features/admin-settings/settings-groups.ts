// The settings page generated from the catalog (SPEC-0010 D16, D18; SPEC-0008
// D20): every key of contracts/settings.yaml lands in exactly one section by
// its prefix, so a key added to the catalog appears on the page without a UI
// change (its label is enforced by settings-text.ts), unless NOT_SHOWN_YET
// holds it back. A section may name the order of its known keys; others follow
// in catalog order.
import { type SettingKey, settingsCatalog } from "@halvo/api-client";
import type { CatalogEntry } from "@/features/admin-settings/settings-model";
import { isLocale } from "@/lib/i18n";

export type SettingsSection =
  | "general"
  | "updates"
  | "appearance"
  | "sign-in"
  | "captcha"
  | "servers"
  | "databases"
  | "proxies"
  | "backups"
  | "logs"
  | "activity"
  | "webhooks"
  | "api"
  | "compat"
  | "daemon"
  | "avatars"
  | "paste"
  | "telemetry"
  | "mail-server"
  | "notifications";

/** The sections of `/admin/settings`, in page order (the catalog groups of D16). */
export const GENERAL_PAGE_SECTIONS: readonly SettingsSection[] = [
  "general",
  "updates",
  "appearance",
  "sign-in",
  "captcha",
  "servers",
  "databases",
  "proxies",
  "backups",
  "logs",
  "activity",
  "webhooks",
  "api",
  "compat",
  "daemon",
  "avatars",
  "paste",
  "telemetry",
];

/** The sections of `/admin/settings/mail`. */
export const MAIL_PAGE_SECTIONS: readonly SettingsSection[] = ["mail-server", "notifications"];

/** Prefix rules, first match wins; anything else is a general setting. */
const RULES: readonly [prefix: string, section: SettingsSection][] = [
  ["mail.notify.", "notifications"],
  ["mail.", "mail-server"],
  ["auth.captcha", "captcha"],
  ["auth.turnstile.", "captcha"],
  ["auth.recaptcha.", "captcha"],
  ["auth.", "sign-in"],
  ["security.", "proxies"],
  ["app.units", "appearance"],
  ["app.default_", "appearance"],
  ["app.avatars.", "avatars"],
  ["app.", "general"],
  ["update.", "updates"],
  // What applies to every game server of the instance, one place for all of it.
  ["servers.", "servers"],
  ["files.", "servers"],
  ["schedules.", "servers"],
  ["transfers.", "servers"],
  ["databases.", "databases"],
  ["logs.", "logs"],
  ["backups.", "backups"],
  ["activity.", "activity"],
  ["webhooks.", "webhooks"],
  ["api.", "api"],
  ["compat.", "compat"],
  ["daemon.", "daemon"],
  ["integrations.paste.", "paste"],
  ["integrations.telemetry.", "telemetry"],
];

/**
 * Settings of the catalog that no section shows, by prefix, because the panel
 * does not act on them yet. Their sections are complete: the task that
 * implements a setting removes its line here (and in the test), and the
 * section, its area and the captcha kind appear. Only tests and the mock panel
 * change the list at run time.
 */
export const NOT_SHOWN_YET: string[] = [
  "integrations.paste.", // TASK-0543
  "integrations.telemetry.", // TASK-0543
  "files.editor_max_bytes", // TASK-0578: stored, but the nodes use a fixed limit
  "compat.", // TASK-0527, with the format choice on the key pages (compatShown)
  "daemon.", // stored, but no code reads them: the nodes connect to the panel, not the other way
];

function isHidden(key: string): boolean {
  return NOT_SHOWN_YET.some((prefix) => key.startsWith(prefix));
}

/** Whether this panel answers tools made for Pterodactyl and Pelican, so that a key for them is of use. */
export function compatShown(): boolean {
  return !isHidden("compat.enabled");
}

/**
 * The choices of an enum setting that the form offers: a kind without its keys
 * is no choice, and neither is a language without translations, unless it is
 * the `stored` one.
 */
export function offeredValues(entry: CatalogEntry, stored?: string): readonly string[] {
  const values = entry.values ?? [];
  if (entry.key === "app.default_locale") {
    return values.filter((value) => isLocale(value) || value === stored);
  }
  return entry.key === "auth.captcha" && isHidden("auth.recaptcha.site_key")
    ? values.filter((value) => value !== "recaptcha")
    : values;
}

const ORDER: Partial<Record<SettingsSection, readonly SettingKey[]>> = {
  general: ["app.name", "app.public_url", "app.debug"],
  updates: ["update.channel", "update.base_url"],
  appearance: ["app.units", "app.default_navigation", "app.default_console_font"],
  "sign-in": ["auth.password_login", "auth.mfa_required"],
  captcha: [
    "auth.captcha",
    "auth.captcha.pow_difficulty",
    "auth.turnstile.site_key",
    "auth.turnstile.secret_key",
    "auth.recaptcha.site_key",
    "auth.recaptcha.secret_key",
  ],
  servers: [
    "servers.description_editable",
    "files.pull_enabled",
    "files.editor_max_bytes",
    "schedules.task_limit",
    "transfers.concurrency",
  ],
  databases: ["databases.client_creation_enabled", "databases.prefer_local_hosts"],
  proxies: ["security.trusted_proxies", "security.edge"],
  "mail-server": [
    // The way mails go out comes first: it decides which fields below count.
    "mail.transport",
    "mail.host",
    "mail.port",
    "mail.encryption",
    "mail.username",
    "mail.password",
    "mail.mailgun_domain",
    "mail.mailgun_region",
    "mail.mailgun_api_key",
    "mail.postmark_token",
    "mail.mandrill_api_key",
    "mail.from_address",
    "mail.from_name",
    "mail.allow_private_network",
  ],
  activity: ["activity.retention_days", "activity.show_admin_on_servers"],
  webhooks: ["webhooks.retention_days", "webhooks.allow_private_network"],
  api: ["api.rate_limit.session", "api.rate_limit.client", "api.rate_limit.application"],
  compat: ["compat.enabled", "compat.websocket.enabled", "compat.cors_origins"],
  daemon: ["daemon.connect_timeout", "daemon.request_timeout"],
  backups: ["backups.throttle_limit", "backups.throttle_period"],
  avatars: ["app.avatars.provider", "app.avatars.upload"],
  paste: [
    "integrations.paste.enabled",
    "integrations.paste.url",
    "integrations.paste.token",
    "integrations.paste.allow_private_network",
  ],
  telemetry: [
    "integrations.telemetry.enabled",
    "integrations.telemetry.url",
    "integrations.telemetry.allow_private_network",
  ],
};

/**
 * The keys that count only for one mail transport (the panel reads no others,
 * internal/panel/mail). A mail key not named here is shown for every transport,
 * so a new catalog key is never hidden by accident.
 */
const TRANSPORT_KEYS: Readonly<Record<string, readonly SettingKey[]>> = {
  smtp: [
    "mail.host",
    "mail.port",
    "mail.encryption",
    "mail.username",
    "mail.password",
    "mail.allow_private_network",
  ],
  mailgun: ["mail.mailgun_domain", "mail.mailgun_region", "mail.mailgun_api_key"],
  postmark: ["mail.postmark_token"],
  mandrill: ["mail.mandrill_api_key"],
};

/** The keys that count only for one captcha kind. */
const CAPTCHA_KIND_KEYS: Readonly<Record<string, readonly SettingKey[]>> = {
  pow: ["auth.captcha.pow_difficulty"],
  turnstile: ["auth.turnstile.site_key", "auth.turnstile.secret_key"],
  recaptcha: ["auth.recaptcha.site_key", "auth.recaptcha.secret_key"],
};

interface SplitKeys {
  /** The keys that count for the choice. */
  used: SettingKey[];
  /** The keys that count only for another choice. */
  other: SettingKey[];
}

function splitKeys(
  section: SettingsSection,
  byChoice: Readonly<Record<string, readonly SettingKey[]>>,
  choice: string,
): SplitKeys {
  const elsewhere = new Set(
    Object.entries(byChoice).flatMap(([name, keys]) => (name === choice ? [] : keys)),
  );
  const keys = sectionKeys(section);
  return {
    used: keys.filter((key) => !elsewhere.has(key)),
    other: keys.filter((key) => elsewhere.has(key)),
  };
}

/** The mail server keys split by the chosen transport. */
export function mailServerKeys(transport: string): SplitKeys {
  return splitKeys("mail-server", TRANSPORT_KEYS, transport);
}

/** The sign-in protection keys split by the chosen captcha kind. */
export function captchaKeys(kind: string): SplitKeys {
  return splitKeys("captcha", CAPTCHA_KIND_KEYS, kind);
}

export function sectionOf(key: string): SettingsSection {
  return RULES.find(([prefix]) => key.startsWith(prefix))?.[1] ?? "general";
}

/** An enum with one value (the preset "custom" of a paste target) asks nothing. */
function hasChoice(entry: (typeof settingsCatalog)[number]): boolean {
  return !("values" in entry) || entry.values.length > 1;
}

/** The keys of a section: the named order first, then the rest in catalog order. */
export function sectionKeys(section: SettingsSection): SettingKey[] {
  const keys = settingsCatalog
    .filter(hasChoice)
    .map((entry) => entry.key)
    .filter((key) => !isHidden(key) && sectionOf(key) === section);
  const named = (ORDER[section] ?? []).filter((key) => keys.includes(key));
  return [...named, ...keys.filter((key) => !named.includes(key))];
}

/**
 * The areas of `/admin/settings` (TASK-0305 round 2, density rule 1): the
 * catalog sections grouped by topic, one area on screen at a time. The URL
 * hash names the area (`#sign-in`), or a section in it (`#settings-captcha`,
 * the deep links of the earlier one-page layout), so every area and section
 * can be linked.
 */
export type SettingsArea =
  | "general"
  | "appearance"
  | "sign-in"
  | "servers"
  | "network"
  | "data"
  | "integrations";

interface AreaEntry {
  id: SettingsArea;
  sections: readonly SettingsSection[];
}

export const SETTINGS_AREAS: readonly AreaEntry[] = [
  { id: "general", sections: ["general", "updates"] },
  { id: "appearance", sections: ["appearance"] },
  { id: "sign-in", sections: ["sign-in", "captcha"] },
  { id: "servers", sections: ["servers", "databases"] },
  { id: "network", sections: ["proxies", "api", "compat", "daemon"] },
  { id: "data", sections: ["backups", "logs", "activity", "webhooks"] },
  // Everything that sends data to a service outside the instance and is not
  // part of signing in or of mail.
  { id: "integrations", sections: ["avatars", "paste", "telemetry"] },
];

/** The areas with something to show, each with its non-empty sections. */
export function shownAreas(): AreaEntry[] {
  return SETTINGS_AREAS.map(({ id, sections }) => ({
    id,
    sections: sections.filter((section) => sectionKeys(section).length > 0),
  })).filter((area) => area.sections.length > 0);
}

/** The area a URL hash (without `#`) opens; unknown hashes open General. */
export function areaOfHash(hash: string): SettingsArea {
  const areas = shownAreas();
  const area = areas.find((entry) => entry.id === hash);
  if (area !== undefined) return area.id;
  if (hash === "settings-branding") return "appearance";
  const section = hash.startsWith("settings-") ? hash.slice("settings-".length) : "";
  return areas.find((entry) => entry.sections.some((s) => s === section))?.id ?? "general";
}
