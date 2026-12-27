// The settings page generated from the catalog (SPEC-0010 D16, D18; SPEC-0008
// D20): every key of contracts/settings.yaml lands in exactly one section by
// its prefix, so a key added to the catalog appears on the page without a UI
// change (its label is enforced by settings-text.ts), unless NOT_SHOWN_YET
// holds it back. A section may name the order of its known keys; others follow
// in catalog order.
import { type SettingKey, settingsCatalog } from "@halvo/api-client";
import type { CatalogEntry } from "@/features/admin-settings/settings-model";

export type SettingsSection =
  | "general"
  | "appearance"
  | "sign-in"
  | "captcha"
  | "proxies"
  | "backups"
  | "activity"
  | "webhooks"
  | "api"
  | "daemon"
  | "mail-server"
  | "notifications";

/** The sections of `/admin/settings`, in page order (the catalog groups of D16). */
export const GENERAL_PAGE_SECTIONS: readonly SettingsSection[] = [
  "general",
  "appearance",
  "sign-in",
  "captcha",
  "proxies",
  "backups",
  "activity",
  "webhooks",
  "api",
  "daemon",
];

/** The sections of `/admin/settings/mail`. */
export const MAIL_PAGE_SECTIONS: readonly SettingsSection[] = ["mail-server", "notifications"];

/** Prefix rules, first match wins; anything else is a general setting. */
const RULES: readonly [prefix: string, section: SettingsSection][] = [
  ["mail.notify.", "notifications"],
  ["mail.", "mail-server"],
  ["auth.captcha", "captcha"],
  ["auth.turnstile.", "captcha"],
  ["auth.", "sign-in"],
  ["security.", "proxies"],
  ["app.units", "appearance"],
  ["app.default_", "appearance"],
  ["app.", "general"],
  ["servers.", "general"],
  ["logs.", "general"],
  ["backups.", "backups"],
  ["activity.", "activity"],
  ["webhooks.", "webhooks"],
  ["api.", "api"],
  ["daemon.", "daemon"],
];

/**
 * Settings of the catalog that no section shows, by prefix: nothing uses them
 * yet, and the panel refuses every value for them (TASK-0512, TASK-0514).
 * TASK-0598 removes this when it adds the integrations section.
 */
const NOT_SHOWN_YET = ["integrations.", "app.avatars.", "auth.recaptcha."] as const;

/**
 * The choices of an enum setting that the form offers. The panel refuses the
 * captcha kind recaptcha until TASK-0548; TASK-0598 removes the exception.
 */
export function offeredValues(entry: CatalogEntry): readonly string[] {
  const values = entry.values ?? [];
  return entry.key === "auth.captcha" ? values.filter((value) => value !== "recaptcha") : values;
}

const ORDER: Partial<Record<SettingsSection, readonly SettingKey[]>> = {
  general: ["app.name", "servers.description_editable", "logs.retention_days", "app.debug"],
  appearance: ["app.units", "app.default_navigation", "app.default_console_font"],
  "sign-in": ["auth.password_login", "auth.mfa_required"],
  captcha: [
    "auth.captcha",
    "auth.captcha.pow_difficulty",
    "auth.turnstile.site_key",
    "auth.turnstile.secret_key",
  ],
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
  daemon: ["daemon.connect_timeout", "daemon.request_timeout"],
  backups: ["backups.throttle_limit", "backups.throttle_period"],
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

/** The mail server keys split by the chosen transport: those that count, and those of the other services. */
export function mailServerKeys(transport: string): { used: SettingKey[]; other: SettingKey[] } {
  const elsewhere = new Set(
    Object.entries(TRANSPORT_KEYS).flatMap(([name, keys]) => (name === transport ? [] : keys)),
  );
  const keys = sectionKeys("mail-server");
  return {
    used: keys.filter((key) => !elsewhere.has(key)),
    other: keys.filter((key) => elsewhere.has(key)),
  };
}

export function sectionOf(key: string): SettingsSection {
  return RULES.find(([prefix]) => key.startsWith(prefix))?.[1] ?? "general";
}

/** The keys of a section: the named order first, then the rest in catalog order. */
export function sectionKeys(section: SettingsSection): SettingKey[] {
  const keys = settingsCatalog
    .map((entry) => entry.key)
    .filter(
      (key) =>
        !NOT_SHOWN_YET.some((prefix) => key.startsWith(prefix)) && sectionOf(key) === section,
    );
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
export type SettingsArea = "general" | "appearance" | "sign-in" | "network" | "data";

export const SETTINGS_AREAS: readonly {
  id: SettingsArea;
  sections: readonly SettingsSection[];
}[] = [
  { id: "general", sections: ["general"] },
  { id: "appearance", sections: ["appearance"] },
  { id: "sign-in", sections: ["sign-in", "captcha"] },
  { id: "network", sections: ["proxies", "api", "daemon"] },
  { id: "data", sections: ["backups", "activity", "webhooks"] },
];

/** The area a URL hash (without `#`) opens; unknown hashes open General. */
export function areaOfHash(hash: string): SettingsArea {
  const area = SETTINGS_AREAS.find((entry) => entry.id === hash);
  if (area !== undefined) return area.id;
  if (hash === "settings-branding") return "appearance";
  const section = hash.startsWith("settings-") ? hash.slice("settings-".length) : "";
  return SETTINGS_AREAS.find((entry) => entry.sections.some((s) => s === section))?.id ?? "general";
}
