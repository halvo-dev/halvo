import { i18n, type Messages } from "@lingui/core";
import type { Schemas } from "@/lib/api";
import localeNames from "@/locales/locales.json";

/** A language the account can store (contract); only such a one can be chosen. */
export type Locale = NonNullable<Schemas["AccountUpdate"]["language"]>;

/** Every language of Halvo (ADR-0046 §8) as a BCP 47 tag, the form `Intl` takes. */
export type KnownLocale = keyof typeof localeNames;

const STORAGE_KEY = "halvo.locale";

const ALL = Object.keys(localeNames) as KnownLocale[];

/** The languages with a team that keeps them complete; the community reviews the others. */
const MAINTAINED: ReadonlySet<KnownLocale> = new Set(["en", "de"]);

const RIGHT_TO_LEFT: ReadonlySet<KnownLocale> = new Set(["ar"]);

/** The name of a locale's directory: pt-BR is in pt_BR, everywhere else it is pt-BR. */
export function localeDirectory(locale: KnownLocale): string {
  return locale.replaceAll("-", "_");
}

/**
 * Audit WEB-02 (TASK-0187): every catalog is its own chunk, loaded when its
 * language is first activated, so the entry chunk carries none of them
 * (Lingui "Dynamic loading of message catalogs"). A catalog exists once it has
 * translations; the build fills what it lacks with English.
 */
const CATALOGS = import.meta.glob<{ messages: Messages }>("../locales/*/messages.po");

const catalogOf = (locale: KnownLocale) =>
  CATALOGS[`../locales/${localeDirectory(locale)}/messages.po`];

/**
 * What the account can store (contract). A language it cannot store would be
 * gone at the next sign-in, so it is not offered. The type check fails here
 * when the contract allows more.
 */
const ACCOUNT_LANGUAGES = { en: true, de: true } satisfies Record<Locale, true>;

/** The languages a person can choose: translated, and the account can store them. */
export function offeredLocales(
  translated: (locale: KnownLocale) => boolean,
  storable: object = ACCOUNT_LANGUAGES,
): KnownLocale[] {
  return ALL.filter((locale) => translated(locale) && Object.hasOwn(storable, locale));
}

const OFFERED = offeredLocales((locale) => catalogOf(locale) !== undefined);

/**
 * The offered languages with their names. A name is in its own language and is
 * not translated.
 */
export const LOCALES = Object.fromEntries(
  OFFERED.map((locale) => [locale, localeNames[locale]]),
) as Record<Locale, string>;

/** Whether the community, not a team of Halvo, reviews the translation. */
export function isCommunityReviewed(locale: string): boolean {
  return isKnownLocale(locale) && !MAINTAINED.has(locale);
}

/** The catalog loads started so far; a failed one is dropped so a later call retries. */
const loading = new Map<KnownLocale, Promise<void>>();
/** The catalogs whose load has finished (their activation happens in the same tick). */
const loaded = new Set<KnownLocale>();

/**
 * Loads the catalog of `locale` once (concurrent calls share the load); does
 * not activate it. A language without translations reads English.
 */
export function loadCatalog(locale: KnownLocale): Promise<void> {
  let pending = loading.get(locale);
  if (pending === undefined) {
    const load = catalogOf(locale) ?? catalogOf("en");
    if (load === undefined) throw new Error("The English catalog is missing");
    pending = load().then(
      ({ messages }) => {
        i18n.load(locale, messages);
        loaded.add(locale);
      },
      (error: unknown) => {
        loading.delete(locale);
        throw error;
      },
    );
    loading.set(locale, pending);
  }
  return pending;
}

export function isKnownLocale(value: string | null | undefined): value is KnownLocale {
  return value !== null && value !== undefined && Object.hasOwn(localeNames, value);
}

/** Whether `value` is a language a person can choose here. */
export function isLocale(value: string | null | undefined): value is Locale {
  return value !== null && value !== undefined && Object.hasOwn(LOCALES, value);
}

/** The locales a BCP 47 tag stands for, the closest first ("de-AT" is "de"). */
export function localesOfTag(tag: string): KnownLocale[] {
  const [language = "", ...rest] = tag.toLowerCase().split(/[-_]/);
  if (language === "pt" && rest.includes("br")) return ["pt-BR", "pt"];
  if (language === "zh") {
    const traditional =
      rest.includes("hant") ||
      (!rest.includes("hans") && rest.some((part) => ["tw", "hk", "mo"].includes(part)));
    return [traditional ? "zh-TW" : "zh-CN"];
  }
  const primary = language === "nb" || language === "nn" ? "no" : language;
  return isKnownLocale(primary) ? [primary] : [];
}

/** The offered language of a BCP 47 tag; undefined for others. */
function localeOfTag(tag: string | null | undefined): Locale | undefined {
  return localesOfTag(tag ?? "").find(isLocale);
}

/**
 * The language before the session is known, and while signed out (SPEC-0013
 * D16, TASK-0125): the choice stored in this browser, then the browser's
 * languages in order, then the instance default, which the panel writes into
 * `<html lang>` (from `Accept-Language`, then `app.default_locale`, TASK-0124),
 * then English. Signed in, the account's language replaces it
 * (`applyAccountRegion`). Call it before the first `activateLocale`, which
 * overwrites `<html lang>`.
 */
export function detectLocale(): Locale {
  try {
    const stored = window.localStorage.getItem(STORAGE_KEY);
    if (isLocale(stored)) return stored;
  } catch {
    // Storage can be unavailable (private mode); fall back to the browser language.
  }
  const browser =
    window.navigator.languages !== undefined && window.navigator.languages.length > 0
      ? window.navigator.languages
      : [window.navigator.language];
  for (const tag of browser) {
    const locale = localeOfTag(tag);
    if (locale !== undefined) return locale;
  }
  return localeOfTag(document.documentElement.lang) ?? "en";
}

/**
 * Test builds only: the catalog activated for a supported locale (the mock
 * build's pseudo-locale en-XA stands in for English, SPEC-0013 D18). Unset in
 * every shipped bundle.
 */
let catalogAlias: ((locale: KnownLocale) => string) | undefined;

export function setCatalogAlias(alias: ((locale: KnownLocale) => string) | undefined): void {
  catalogAlias = alias;
}

/** The writing direction of a language tag; it also decides for ar-EG. */
export function directionOf(tag: string): "ltr" | "rtl" {
  return localesOfTag(tag).some((locale) => RIGHT_TO_LEFT.has(locale)) ? "rtl" : "ltr";
}

/** Counts activation requests, so only the latest one switches the language. */
let activation = 0;

/** The language whose catalog the latest request still loads. */
let awaited: KnownLocale | undefined;

/** The language chosen last: the one still loading, else the one shown. */
export function chosenLocale(): string {
  return awaited ?? i18n.locale;
}

/**
 * Switches the UI to `locale` once its catalog is loaded (TASK-0187): until
 * then the language shown stays the previous one, so nothing renders in a
 * mix of both or as message ids. A catalog that is already loaded activates
 * in the same tick. When requests overlap, the latest one wins even if an
 * earlier catalog arrives after it. Rejects when the catalog cannot be
 * loaded; the shown language is then unchanged.
 */
export async function activateLocale(locale: KnownLocale, { persist = false } = {}): Promise<void> {
  const request = ++activation;
  awaited = undefined;
  if (!loaded.has(locale)) {
    awaited = locale;
    try {
      await loadCatalog(locale);
    } finally {
      if (request === activation) awaited = undefined;
    }
    if (request !== activation) return;
  }
  const catalog = catalogAlias?.(locale) ?? locale;
  i18n.activate(catalog);
  document.documentElement.lang = catalog;
  document.documentElement.dir = directionOf(catalog);
  if (!persist) return;
  try {
    window.localStorage.setItem(STORAGE_KEY, locale);
  } catch {
    // Not persisting is acceptable.
  }
}

export { i18n };
