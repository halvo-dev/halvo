import { useSyncExternalStore } from "react";

export type ThemePreference = "system" | "light" | "dark";

const STORAGE_KEY = "halvo.theme";
const CONTRAST_STORAGE_KEY = "halvo.contrast";
const listeners = new Set<() => void>();

type ContrastPreference = "system" | "more" | "normal";

function contrastQuery(): MediaQueryList | undefined {
  return typeof window.matchMedia === "function"
    ? window.matchMedia("(prefers-contrast: more)")
    : undefined;
}

function readContrast(): ContrastPreference {
  try {
    const value = window.localStorage.getItem(CONTRAST_STORAGE_KEY);
    if (value === "more" || value === "normal") return value;
  } catch {
    // Storage unavailable: follow the system until a choice is made in this tab.
  }
  return "system";
}

function darkQuery(): MediaQueryList | undefined {
  return typeof window.matchMedia === "function"
    ? window.matchMedia("(prefers-color-scheme: dark)")
    : undefined;
}

function readStored(): ThemePreference {
  try {
    const value = window.localStorage.getItem(STORAGE_KEY);
    if (value === "light" || value === "dark" || value === "system") return value;
  } catch {
    // Storage unavailable: the default below.
  }
  // TASK-0262: dark ("Nachtrelief") is the default; a stored choice wins.
  // index.html ships <html class="dark">, so the first paint matches it.
  return "dark";
}

let preference: ThemePreference = readStored();
let contrastPreference = readContrast();
let highContrast = false;

/** The page colours of index.html's `theme-color` metas (Nachtrelief / Tageskarte). */
const THEME_COLOR = { dark: "#0a0f13", light: "#f3f1ec" } as const;
const KLARSICHT_THEME_COLOR = { dark: "#05080a", light: "#f7f5f0" } as const;

/**
 * MWG `dark-mode-toggle`: index.html picks the browser chrome colour by the
 * system scheme (`media`); a chosen theme overrides that, so both metas carry
 * the chosen page colour. "System" gives each meta its own colour back.
 */
function syncThemeColor(dark: boolean): void {
  const colors = highContrast ? KLARSICHT_THEME_COLOR : THEME_COLOR;
  for (const meta of document.querySelectorAll<HTMLMetaElement>('meta[name="theme-color"]')) {
    const own = meta.media?.includes("dark") ? colors.dark : colors.light;
    meta.content = preference === "system" ? own : dark ? colors.dark : colors.light;
  }
}

function apply(): void {
  const dark = preference === "dark" || (preference === "system" && darkQuery()?.matches === true);
  highContrast =
    contrastPreference === "more" ||
    (contrastPreference === "system" && contrastQuery()?.matches === true);
  document.documentElement.classList.toggle("dark", dark);
  document.documentElement.classList.toggle("klarsicht", highContrast);
  syncThemeColor(dark);
  for (const listener of listeners) listener();
}

/**
 * Applies the stored preference, follows system changes while set to
 * "system", and follows a choice made in another tab (`storage` event, MWG
 * `dark-mode-toggle`).
 */
export function initTheme(): () => void {
  apply();
  const scheme = darkQuery();
  const contrast = contrastQuery();
  scheme?.addEventListener("change", apply);
  contrast?.addEventListener("change", apply);
  const onStorage = (event: StorageEvent) => {
    if (event.key !== STORAGE_KEY && event.key !== CONTRAST_STORAGE_KEY && event.key !== null) {
      return;
    }
    preference = readStored();
    contrastPreference = readContrast();
    apply();
  };
  window.addEventListener("storage", onStorage);
  return () => {
    scheme?.removeEventListener("change", apply);
    contrast?.removeEventListener("change", apply);
    window.removeEventListener("storage", onStorage);
  };
}

export function setThemePreference(next: ThemePreference): void {
  preference = next;
  try {
    window.localStorage.setItem(STORAGE_KEY, next);
  } catch {
    // Not persisting is acceptable.
  }
  apply();
}

/** Contrast and color scheme are independent, as in the Klarsicht mockup. */
export function setHighContrast(enabled: boolean): void {
  contrastPreference = enabled ? "more" : "normal";
  try {
    window.localStorage.setItem(CONTRAST_STORAGE_KEY, contrastPreference);
  } catch {
    // The choice still applies for this tab when storage is blocked.
  }
  apply();
}

export function useHighContrast(): boolean {
  return useSyncExternalStore(subscribe, () => highContrast);
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function useThemePreference(): ThemePreference {
  return useSyncExternalStore(subscribe, () => preference);
}
