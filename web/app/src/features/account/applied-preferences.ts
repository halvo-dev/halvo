// The consumers of the stored display preferences (SPEC-0009 D25, TASK-0180):
// the navigation layout of the app shell and the console font, size and
// scrollback. Every value is read defensively: the account query is the
// contract type, but a stored value from an older or newer panel must never
// break the shell or the console, so an unknown option falls back to the
// default and a number is clamped to the contract range.
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
import { accountQueryKey, accountQueryOptions } from "@/features/account/account-queries";
import type { Schemas } from "@/lib/api";
import { setDisplayTimeZone, setInstanceUnitSystem, setUnitSystem } from "@/lib/format";
import { activateLocale, i18n, isLocale } from "@/lib/i18n";
import { useCurrentUser } from "@/lib/session";

type Preferences = Schemas["AccountPreferences"];
export type NavigationLayout = Preferences["navigation"];
export type ConsoleFontFamily = Preferences["console_font_family"];

/** The ranges of `AccountPreferences` (D25). */
export const PREFERENCE_LIMITS = {
  console_font_size: { min: 10, max: 24 },
  console_scrollback: { min: 500, max: 100_000 },
  graph_period_minutes: { min: 1, max: 60 },
} as const;

/**
 * What the account stores but no part of the app reads yet (TASK-0599). The
 * preferences page says so next to each of them. The task that applies one
 * removes it here: the shell (TASK-0600) all but the last, the console
 * (TASK-0590) `use_custom_console_font`.
 */
export type UnappliedPreference =
  | "navigation_mixed"
  | "content_width"
  | "button_style"
  | "redirect_to_admin"
  | "use_custom_console_font";
export const NOT_APPLIED_YET: ReadonlySet<UnappliedPreference> = new Set([
  "navigation_mixed",
  "content_width",
  "button_style",
  "redirect_to_admin",
  "use_custom_console_font",
]);

const NAVIGATION_LAYOUTS: readonly NavigationLayout[] = ["sidebar", "top"];
export const CONSOLE_FONT_FAMILIES: readonly ConsoleFontFamily[] = [
  "system",
  "jetbrains_mono",
  "fira_code",
  "source_code_pro",
  "ibm_plex_mono",
];

export const DEFAULT_NAVIGATION: NavigationLayout = "sidebar";

/** What the console shows until the account is loaded, or for an unusable value. */
export const DEFAULT_CONSOLE_SETTINGS: ConsoleSettings = {
  fontFamily: "system",
  fontSize: 14,
  scrollback: 5000,
};

export interface ConsoleSettings {
  fontFamily: ConsoleFontFamily;
  fontSize: number;
  scrollback: number;
}

const SYSTEM_MONOSPACE =
  'ui-monospace, SFMono-Regular, Menlo, Consolas, "Liberation Mono", monospace';

/**
 * The CSS font stack of each option. Only these fixed strings ever reach
 * xterm.js; the bundled family comes first and the system stack stays the
 * fallback while it loads (or if it cannot load). terminal.css repeats them
 * per `data-console-font` value.
 */
export const CONSOLE_FONT_STACKS: Readonly<Record<ConsoleFontFamily, string>> = {
  system: SYSTEM_MONOSPACE,
  jetbrains_mono: `"JetBrains Mono", ${SYSTEM_MONOSPACE}`,
  fira_code: `"Fira Code", ${SYSTEM_MONOSPACE}`,
  source_code_pro: `"Source Code Pro", ${SYSTEM_MONOSPACE}`,
  ibm_plex_mono: `"IBM Plex Mono", ${SYSTEM_MONOSPACE}`,
};

function isOneOf<T extends string>(options: readonly T[], value: unknown): value is T {
  return typeof value === "string" && (options as readonly string[]).includes(value);
}

/**
 * A whole number inside `limits`: a finite number is rounded and clamped to
 * the nearest bound; anything else (a string, NaN, null, missing) is
 * `fallback`.
 */
export function clampToRange(
  value: unknown,
  limits: { readonly min: number; readonly max: number },
  fallback: number,
): number {
  if (typeof value !== "number" || !Number.isFinite(value)) return fallback;
  return Math.min(limits.max, Math.max(limits.min, Math.round(value)));
}

function field(preferences: unknown, key: string): unknown {
  if (typeof preferences !== "object" || preferences === null) return undefined;
  return Object.hasOwn(preferences, key)
    ? (preferences as Record<string, unknown>)[key]
    : undefined;
}

/** The navigation layout of `preferences`; `sidebar` for anything unknown. */
export function navigationLayoutOf(preferences: unknown): NavigationLayout {
  const value = field(preferences, "navigation");
  return isOneOf(NAVIGATION_LAYOUTS, value) ? value : DEFAULT_NAVIGATION;
}

/** The console settings of `preferences`, each one valid on its own. */
export function consoleSettingsOf(preferences: unknown): ConsoleSettings {
  const family = field(preferences, "console_font_family");
  return {
    fontFamily: isOneOf(CONSOLE_FONT_FAMILIES, family)
      ? family
      : DEFAULT_CONSOLE_SETTINGS.fontFamily,
    fontSize: clampToRange(
      field(preferences, "console_font_size"),
      PREFERENCE_LIMITS.console_font_size,
      DEFAULT_CONSOLE_SETTINGS.fontSize,
    ),
    scrollback: clampToRange(
      field(preferences, "console_scrollback"),
      PREFERENCE_LIMITS.console_scrollback,
      DEFAULT_CONSOLE_SETTINGS.scrollback,
    ),
  };
}

const LAYOUT_KEY_PREFIX = "halvo.navigation.";

/** The layout this browser last saw for `userId`; a per-viewer hint only, never authoritative. */
export function rememberedLayout(userId: string | undefined): NavigationLayout | undefined {
  if (userId === undefined) return undefined;
  try {
    const value = window.localStorage.getItem(LAYOUT_KEY_PREFIX + userId);
    return isOneOf(NAVIGATION_LAYOUTS, value) ? value : undefined;
  } catch {
    return undefined;
  }
}

function rememberLayout(userId: string, layout: NavigationLayout): void {
  try {
    window.localStorage.setItem(LAYOUT_KEY_PREFIX + userId, layout);
  } catch {
    // Storage blocked or full: the account stays the source; only the hint is lost.
  }
}

/**
 * The navigation layout of the signed-in account. The `_app` route loads the
 * account before the first render; the preferences page writes every save
 * into the same query, so a saved layout applies at once. If the account is
 * not there (slow or failed), the layout this browser last saw for the user
 * is used, then the sidebar.
 */
export function useNavigationLayout(): NavigationLayout {
  const user = useCurrentUser();
  const account = useQuery(accountQueryOptions);
  const known =
    account.data === undefined ? undefined : navigationLayoutOf(account.data.preferences);
  const userId = user?.id;
  useEffect(() => {
    if (userId !== undefined && known !== undefined) rememberLayout(userId, known);
  }, [userId, known]);
  return known ?? rememberedLayout(userId) ?? DEFAULT_NAVIGATION;
}

/** The console settings of the signed-in account (defaults until it is loaded). */
export function useConsoleSettings(): ConsoleSettings {
  const account = useQuery(accountQueryOptions);
  return consoleSettingsOf(account.data?.preferences);
}

/** The graph period of the live charts (default 10 minutes until the account is loaded). */
export const DEFAULT_GRAPH_PERIOD_MINUTES = 10;

/** SPEC-0014 D57: the live charts cover the account's `graph_period_minutes` (1–60). */
export function graphPeriodOf(preferences: unknown): number {
  return clampToRange(
    field(preferences, "graph_period_minutes"),
    PREFERENCE_LIMITS.graph_period_minutes,
    DEFAULT_GRAPH_PERIOD_MINUTES,
  );
}

export function useGraphPeriodMinutes(): number {
  const account = useQuery(accountQueryOptions);
  return graphPeriodOf(account.data?.preferences);
}

/** Tabs of this browser tell each other that the account changed (no data in the message). */
const ACCOUNT_CHANNEL = "halvo.account";
const ACCOUNT_CHANGED = "account-changed";
/** Identifies this tab, so its own shell does not refetch what it just wrote into the cache. */
const TAB_ID = Math.random().toString(36).slice(2);

function openAccountChannel(): BroadcastChannel | undefined {
  try {
    return typeof BroadcastChannel === "function"
      ? new BroadcastChannel(ACCOUNT_CHANNEL)
      : undefined;
  } catch {
    return undefined;
  }
}

/**
 * Tells the other tabs that this tab saved the account, so an open console or
 * shell there applies the new preferences without a reload. Only a marker is
 * sent; each tab reads the account itself.
 */
export function announceAccountChange(): void {
  const channel = openAccountChannel();
  if (channel === undefined) return;
  try {
    channel.postMessage({ type: ACCOUNT_CHANGED, from: TAB_ID });
  } catch {
    // The save itself succeeded; other tabs then pick it up on their next read.
  } finally {
    channel.close();
  }
}

/** Refetches the account when another tab announces a change (mounted once, by the app shell). */
export function useAccountChangeSync(): void {
  const queryClient = useQueryClient();
  useEffect(() => {
    const channel = openAccountChannel();
    if (channel === undefined) return;
    channel.onmessage = (event: MessageEvent) => {
      const data: unknown = event.data;
      if (typeof data !== "object" || data === null) return;
      if (field(data, "type") !== ACCOUNT_CHANGED || field(data, "from") === TAB_ID) return;
      void queryClient.invalidateQueries({ queryKey: accountQueryKey, exact: true });
    };
    return () => channel.close();
  }, [queryClient]);
}

/**
 * SPEC-0013 D16 (TASK-0125): signed in, the account's language wins over the
 * choice stored in this browser, `Accept-Language` and the instance default,
 * and every date is shown in the account's time zone. The language is also
 * stored as this browser's choice, so the sign-in page after a sign-out keeps
 * it. An unknown value (a newer panel) changes nothing. The account's units
 * choice applies to every size, else the instance's `app.units` that the
 * account carries as `preferences.instance_units` (SPEC-0014 D40). The time
 * zone and units apply at once; the returned promise settles when the
 * language does (it never rejects).
 */
export function applyAccountRegion(account: {
  language: string;
  timezone: string;
  preferences?: { units?: string | null; instance_units?: string | undefined } | undefined;
}): Promise<void> {
  setDisplayTimeZone(account.timezone);
  // SPEC-0014 D40: the account's unit choice wins; null follows the
  // instance's app.units, which every account reads here (no settings
  // permission needed); an unknown value is binary.
  const instanceUnits = account.preferences?.instance_units;
  setInstanceUnitSystem(
    instanceUnits === "decimal" || instanceUnits === "binary" ? instanceUnits : undefined,
  );
  const units = account.preferences?.units;
  setUnitSystem(units === "decimal" || units === "binary" ? units : undefined);
  // TASK-0187: resolves once the language is active (its catalog may still
  // have to load). A catalog that cannot be loaded keeps the language shown.
  if (isLocale(account.language) && account.language !== i18n.locale) {
    return activateLocale(account.language, { persist: true }).catch(() => undefined);
  }
  return Promise.resolve();
}

/**
 * Keeps the language and time zone of the app on the account's (mounted
 * once, by the app shell): the `_app` route applies them before the first
 * render, this follows a later change (the preferences page, another tab,
 * an account that loaded after the first render). Leaving the signed-in part
 * of the app goes back to the browser's time zone.
 */
export function useAccountRegion(): void {
  const account = useQuery(accountQueryOptions).data;
  const language = account?.language;
  const timezone = account?.timezone;
  const units = field(account?.preferences, "units");
  const instanceUnits = field(account?.preferences, "instance_units");
  useEffect(() => {
    if (language !== undefined && timezone !== undefined) {
      void applyAccountRegion({
        language,
        timezone,
        preferences: {
          units: typeof units === "string" ? units : null,
          instance_units: typeof instanceUnits === "string" ? instanceUnits : undefined,
        },
      });
    }
  }, [language, timezone, units, instanceUnits]);
  useEffect(
    () => () => {
      setDisplayTimeZone(undefined);
      setUnitSystem(undefined);
      setInstanceUnitSystem(undefined);
    },
    [],
  );
}
