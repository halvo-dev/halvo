import { i18n, type Messages } from "@lingui/core";
import localeNames from "@/locales/locales.json";

/**
 * A language of Halvo (ADR-0046 §8) as a BCP 47 tag, the form `Intl` takes. The
 * contract has the same list; the type check of i18n.test.ts compares the two.
 */
export type Locale = keyof typeof localeNames;

const STORAGE_KEY = "halvo.locale";

const ALL = Object.keys(localeNames) as Locale[];

/** The languages that people wrote and keep complete; the others are machine translations. */
const MAINTAINED: ReadonlySet<Locale> = new Set(["en", "de"]);

const RIGHT_TO_LEFT: ReadonlySet<Locale> = new Set(["ar"]);

/** The name of a locale's directory: pt-BR is in pt_BR, everywhere else it is pt-BR. */
export function localeDirectory(locale: Locale): string {
  return locale.replaceAll("-", "_");
}

/**
 * Audit WEB-02 (TASK-0187): every catalog is loaded when its language is first
 * activated, so the entry chunk carries none of them (Lingui "Dynamic loading of
 * message catalogs"). A catalog exists once it has translations; the build fills
 * what it lacks with English. TASK-0690: the build makes two chunks of each
 * (scripts/catalog-split.ts), the texts of the pages without a session and the
 * others, which the `_app` route waits for.
 */
const CATALOGS = {
  signedOut: import.meta.glob<{ messages: Messages }>("../locales/*/messages.po", {
    query: "?signed-out",
  }),
  signedIn: import.meta.glob<{ messages: Messages }>("../locales/*/messages.po", {
    query: "?signed-in",
  }),
};
type Part = keyof typeof CATALOGS;

const catalogOf = (locale: Locale, part: Part = "signedOut") =>
  CATALOGS[part][`../locales/${localeDirectory(locale)}/messages.po`];

/**
 * The languages a person can choose, those with translations, and their names.
 * A name is in its own language and is not translated.
 */
export const LOCALES = Object.fromEntries(
  ALL.filter((locale) => catalogOf(locale) !== undefined).map((locale) => [
    locale,
    localeNames[locale],
  ]),
) as Partial<Record<Locale, string>>;

/** The name of any language of Halvo, translated or not; other values stay as they are. */
export function localeName(value: string): string {
  return isKnownLocale(value) ? localeNames[value] : value;
}

/** Whether the translation was made by a machine; the community can correct it. */
export function isMachineTranslated(locale: string): boolean {
  return isKnownLocale(locale) && !MAINTAINED.has(locale);
}

/** The loads started so far; a failed one is dropped so a later call retries. */
const loading: Record<Part, Map<Locale, Promise<void>>> = {
  signedOut: new Map(),
  signedIn: new Map(),
};
/** The parts whose load has finished (their activation happens in the same tick). */
const loaded: Record<Part, Set<Locale>> = { signedOut: new Set(), signedIn: new Set() };

/** Whether a signed-in page was opened: from then on a language needs both parts. */
let signedIn = false;

function loadPart(locale: Locale, part: Part): Promise<void> {
  let pending = loading[part].get(locale);
  if (pending === undefined) {
    const load = catalogOf(locale, part) ?? catalogOf("en", part);
    if (load === undefined) throw new Error("The English catalog is missing");
    pending = load().then(
      ({ messages }) => {
        i18n.load(locale, messages);
        loaded[part].add(locale);
      },
      (error: unknown) => {
        loading[part].delete(locale);
        throw error;
      },
    );
    loading[part].set(locale, pending);
  }
  return pending;
}

const isLoaded = (locale: Locale) =>
  loaded.signedOut.has(locale) && (!signedIn || loaded.signedIn.has(locale));

/**
 * Loads the texts of `locale` that the pages open so far need, once (concurrent
 * calls share the load); does not activate them. A language without
 * translations reads English.
 */
export async function loadCatalog(locale: Locale): Promise<void> {
  await Promise.all([
    loadPart(locale, "signedOut"),
    signedIn ? loadPart(locale, "signedIn") : undefined,
  ]);
}

/**
 * Starts loading the texts of the signed-in pages in the language shown, for
 * later. A failure is left to `activateSignedInTexts`, which tries again.
 */
export function preloadSignedInTexts(): void {
  if (shown !== undefined) loadPart(shown, "signedIn").catch(() => undefined);
}

/**
 * Resolves once every text is there in the language shown; a signed-in page
 * renders after it. If they cannot be loaded, the app goes on in English, and
 * rejects without that too.
 */
export async function activateSignedInTexts(): Promise<void> {
  signedIn = true;
  try {
    // The language can change while its texts load.
    while (shown !== undefined && !isLoaded(shown)) await loadCatalog(shown);
  } catch (error) {
    if (shown === "en") throw error;
    console.error("Catalog could not be loaded, falling back to English", error);
    await activateLocale("en");
  }
}

export function isKnownLocale(value: string | null | undefined): value is Locale {
  return value !== null && value !== undefined && Object.hasOwn(localeNames, value);
}

/** Whether `value` is a language a person can choose here. */
export function isLocale(value: string | null | undefined): value is Locale {
  return value !== null && value !== undefined && Object.hasOwn(LOCALES, value);
}

/** The locales a BCP 47 tag stands for, the closest first ("de-AT" is "de"). */
export function localesOfTag(tag: string): Locale[] {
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
let catalogAlias: ((locale: Locale) => string) | undefined;

export function setCatalogAlias(alias: ((locale: Locale) => string) | undefined): void {
  catalogAlias = alias;
}

/** The writing direction of a language tag; it also decides for ar-EG. */
export function directionOf(tag: string): "ltr" | "rtl" {
  return localesOfTag(tag).some((locale) => RIGHT_TO_LEFT.has(locale)) ? "rtl" : "ltr";
}

/** Counts activation requests, so only the latest one switches the language. */
let activation = 0;

/** The language whose catalog the latest request still loads. */
let awaited: Locale | undefined;

/** The language activated last (`i18n.locale` can be its alias). */
let shown: Locale | undefined;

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
export async function activateLocale(locale: Locale, { persist = false } = {}): Promise<void> {
  const request = ++activation;
  awaited = undefined;
  // Opening a signed-in page meanwhile adds the texts of those pages.
  while (!isLoaded(locale)) {
    awaited = locale;
    try {
      await loadCatalog(locale);
    } finally {
      if (request === activation) awaited = undefined;
    }
    if (request !== activation) return;
  }
  shown = locale;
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
