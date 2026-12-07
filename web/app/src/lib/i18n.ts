import { i18n, type Messages } from "@lingui/core";

/** Language names are shown in their own language and are not translated. */
export const LOCALES = { en: "English", de: "Deutsch" } as const;
export type Locale = keyof typeof LOCALES;

const STORAGE_KEY = "halvo.locale";

/**
 * Audit WEB-02 (TASK-0187): every catalog is its own chunk, loaded when its
 * language is first activated, so the entry chunk carries none of them
 * (Lingui "Dynamic loading of message catalogs"). The import paths are
 * literal so Vite emits exactly one chunk per locale.
 */
const CATALOGS: Record<Locale, () => Promise<{ messages: Messages }>> = {
  en: () => import("@/locales/en/messages.po"),
  de: () => import("@/locales/de/messages.po"),
};

/** The catalog loads started so far; a failed one is dropped so a later call retries. */
const loading = new Map<Locale, Promise<void>>();
/** The catalogs whose load has finished (their activation happens in the same tick). */
const loaded = new Set<Locale>();

/** Loads the catalog of `locale` once (concurrent calls share the load); does not activate it. */
export function loadCatalog(locale: Locale): Promise<void> {
  let pending = loading.get(locale);
  if (pending === undefined) {
    pending = CATALOGS[locale]().then(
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

export function isLocale(value: string | null | undefined): value is Locale {
  return value !== null && value !== undefined && Object.hasOwn(LOCALES, value);
}

/** The supported language of a BCP 47 tag ("de-AT" is "de"); undefined for others. */
function localeOfTag(tag: string | null | undefined): Locale | undefined {
  const primary = (tag ?? "").split("-")[0]?.toLowerCase();
  return isLocale(primary) ? primary : undefined;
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

/** Counts activation requests, so only the latest one switches the language. */
let activation = 0;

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
  if (!loaded.has(locale)) {
    await loadCatalog(locale);
    if (request !== activation) return;
  }
  const catalog = catalogAlias?.(locale) ?? locale;
  i18n.activate(catalog);
  document.documentElement.lang = catalog;
  if (!persist) return;
  try {
    window.localStorage.setItem(STORAGE_KEY, locale);
  } catch {
    // Not persisting is acceptable.
  }
}

export { i18n };
