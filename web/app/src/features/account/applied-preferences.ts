// The consumers of the stored display preferences (SPEC-0009 D25, TASK-0180,
// TASK-0600): the navigation layout, content width and button style of the app
// shell, the page after a sign-in, and the console font, size and scrollback. Every value is read defensively: the account query is the
// contract type, but a stored value from an older or newer panel must never
// break the shell or the console, so an unknown option falls back to the
// default and a number is clamped to the contract range.
import { type QueryClient, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
import { accountQueryKey, accountQueryOptions } from "@/features/account/account-queries";
import { type AdminGrants, adminGrantsQueryOptions } from "@/lib/admin-grants";
import type { Schemas } from "@/lib/api";
import { setDisplayTimeZone, setInstanceUnitSystem, setUnitSystem } from "@/lib/format";
import { activateLocale, i18n, isLocale } from "@/lib/i18n";
import { sessionQueryOptions, useCurrentUser } from "@/lib/session";

type Preferences = Schemas["AccountPreferences"];
export type NavigationLayout = Preferences["navigation"];
export type ContentWidth = NonNullable<Preferences["content_width"]>;
export type ButtonStyle = NonNullable<Preferences["button_style"]>;
export type ConsoleFontFamily = Preferences["console_font_family"];

/** The ranges of `AccountPreferences` (D25). */
export const PREFERENCE_LIMITS = {
  console_font_size: { min: 10, max: 24 },
  console_scrollback: { min: 500, max: 100_000 },
  graph_period_minutes: { min: 1, max: 60 },
} as const;

const NAVIGATION_LAYOUTS: readonly NavigationLayout[] = ["sidebar", "top", "mixed"];
const CONTENT_WIDTHS: readonly ContentWidth[] = ["default", "narrow", "wide", "full"];
const BUTTON_STYLES: readonly ButtonStyle[] = ["icon", "icon_button"];
export const CONSOLE_FONT_FAMILIES: readonly ConsoleFontFamily[] = [
  "system",
  "jetbrains_mono",
  "fira_code",
  "source_code_pro",
  "ibm_plex_mono",
];

export const DEFAULT_NAVIGATION: NavigationLayout = "sidebar";

/** What the app shell takes from the account. */
export interface ShellPreferences {
  navigation: NavigationLayout;
  contentWidth: ContentWidth;
  /** Never chosen looks like `icon`: Halvo's buttons have their label anyway. */
  buttonStyle: ButtonStyle;
}

/** What the console shows until the account is loaded, or for an unusable value. */
export const DEFAULT_CONSOLE_SETTINGS: ConsoleSettings = {
  fontFamily: "system",
  fontSize: 14,
  scrollback: 5000,
  ownFont: false,
};

export interface ConsoleSettings {
  fontFamily: ConsoleFontFamily;
  fontSize: number;
  scrollback: number;
  /** The account uses its uploaded font; `fontFamily` stands in while it is not there. */
  ownFont: boolean;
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

/** The shell's part of `preferences`, each one valid on its own. */
export function shellPreferencesOf(preferences: unknown): ShellPreferences {
  const width = field(preferences, "content_width");
  const style = field(preferences, "button_style");
  return {
    navigation: navigationLayoutOf(preferences),
    contentWidth: isOneOf(CONTENT_WIDTHS, width) ? width : DEFAULT_SHELL.contentWidth,
    buttonStyle: isOneOf(BUTTON_STYLES, style) ? style : DEFAULT_SHELL.buttonStyle,
  };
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
    ownFont:
      field(preferences, "use_custom_console_font") === true &&
      field(preferences, "has_custom_console_font") === true,
  };
}

const DEFAULT_SHELL: ShellPreferences = {
  navigation: DEFAULT_NAVIGATION,
  contentWidth: "default",
  buttonStyle: "icon",
};

/**
 * What this browser last saw per user; hints only, never authoritative. A
 * default value is not stored: no entry means the default.
 */
const REMEMBERED = {
  navigation: { prefix: "halvo.navigation.", options: NAVIGATION_LAYOUTS },
  contentWidth: { prefix: "halvo.content-width.", options: CONTENT_WIDTHS },
  buttonStyle: { prefix: "halvo.button-style.", options: BUTTON_STYLES },
} as const;

function remembered<K extends keyof ShellPreferences>(
  key: K,
  userId: string | undefined,
): ShellPreferences[K] | undefined {
  if (userId === undefined) return undefined;
  const options: readonly string[] = REMEMBERED[key].options;
  try {
    const value = window.localStorage.getItem(REMEMBERED[key].prefix + userId);
    return isOneOf(options, value) ? (value as ShellPreferences[K]) : undefined;
  } catch {
    return undefined;
  }
}

function remember(key: keyof ShellPreferences, userId: string, value: string): void {
  const name = REMEMBERED[key].prefix + userId;
  try {
    if (value === DEFAULT_SHELL[key]) window.localStorage.removeItem(name);
    else window.localStorage.setItem(name, value);
  } catch {
    // Storage blocked or full: the account stays the source; only the hint is lost.
  }
}

/** The layout this browser last saw for `userId`; a per-viewer hint only, never authoritative. */
export function rememberedLayout(userId: string | undefined): NavigationLayout | undefined {
  return remembered("navigation", userId);
}

/**
 * The shell's preferences of the signed-in account. The `_app` route loads the
 * account before the first render; the preferences page writes every save
 * into the same query, so a saved choice applies at once. If the account is
 * not there (slow or failed), the values this browser last saw for the user
 * are used, then the defaults.
 */
export function useShellPreferences(): ShellPreferences {
  const user = useCurrentUser();
  const account = useQuery(accountQueryOptions);
  const known =
    account.data === undefined ? undefined : shellPreferencesOf(account.data.preferences);
  const userId = user?.id;
  const accountId = account.data?.id;
  const { navigation, contentWidth, buttonStyle } = known ?? {};
  useEffect(() => {
    // Another tab may have signed in as someone else between the two reads.
    if (userId === undefined || accountId !== userId) return;
    if (navigation !== undefined) remember("navigation", userId, navigation);
    if (contentWidth !== undefined) remember("contentWidth", userId, contentWidth);
    if (buttonStyle !== undefined) remember("buttonStyle", userId, buttonStyle);
  }, [userId, accountId, navigation, contentWidth, buttonStyle]);
  return (
    known ?? {
      navigation: remembered("navigation", userId) ?? DEFAULT_SHELL.navigation,
      contentWidth: remembered("contentWidth", userId) ?? DEFAULT_SHELL.contentWidth,
      buttonStyle: remembered("buttonStyle", userId) ?? DEFAULT_SHELL.buttonStyle,
    }
  );
}

/** How long pages wait for the account in total (the page after a sign-in, its shell). */
const ACCOUNT_WAIT_MS = 1500;

/**
 * When the waiting for an account is over, per account query of the cache. A
 * sign-in clears the cache, so it starts anew; every later navigation goes on
 * at once, and the shell follows when a late answer comes.
 */
const waitEnds = new WeakMap<object, number>();

/** Resolves when `promise` settles or after `ms`, whichever comes first. */
async function settleWithin(promise: Promise<unknown>, ms: number): Promise<void> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  await Promise.race([
    promise.catch(() => undefined),
    new Promise<void>((resolve) => {
      timer = setTimeout(resolve, ms);
    }),
  ]);
  clearTimeout(timer);
}

/** Waits for `load`, which reads the account first, within the limit of that account. */
function waitForAccount(queryClient: QueryClient, load: Promise<unknown>): Promise<void> {
  const query = queryClient.getQueryCache().find({ queryKey: accountQueryKey, exact: true });
  const now = performance.now();
  if (query === undefined) return settleWithin(load, ACCOUNT_WAIT_MS);
  const end = waitEnds.get(query) ?? now + ACCOUNT_WAIT_MS;
  waitEnds.set(query, end);
  return settleWithin(load, Math.max(0, end - now));
}

function loadAccount(queryClient: QueryClient) {
  return queryClient.ensureQueryData({ ...accountQueryOptions, retry: false });
}

function loadGrants(queryClient: QueryClient, userId: string): Promise<AdminGrants> {
  return queryClient.ensureQueryData({ ...adminGrantsQueryOptions(userId), retry: false });
}

/**
 * Loads what the first render of the shell depends on, so nothing jumps: the
 * account and, for both bars, the admin rights (without an admin page there is
 * no sidebar, `splitNavigation`). A failed or slow read never blocks the page:
 * the shell then renders with the values this browser remembers.
 */
export function loadShell(queryClient: QueryClient): Promise<void> {
  const load = async () => {
    const account = await loadAccount(queryClient);
    if (navigationLayoutOf(account.preferences) !== "mixed") return;
    const user = queryClient.getQueryData(sessionQueryOptions.queryKey)?.user;
    if (user !== undefined && !user.root_admin) await loadGrants(queryClient, user.id);
  };
  return waitForAccount(queryClient, load());
}

export type StartPage = "/servers" | "/admin";

/**
 * Where a sign-in without a target page goes (`redirect_to_admin`): the admin
 * area if the account wants it and has admin rights, else the server list.
 * Both are fixed paths. A failed or slow read means the server list.
 */
export async function startPageAfterSignIn(queryClient: QueryClient): Promise<StartPage> {
  const start: { page: StartPage } = { page: "/servers" };
  const decide = async () => {
    const account = await loadAccount(queryClient);
    if (field(account.preferences, "redirect_to_admin") !== true) return;
    const grants = account.root_admin ? undefined : await loadGrants(queryClient, account.id);
    if (account.root_admin || grants?.root === true || (grants?.grants.length ?? 0) > 0) {
      start.page = "/admin";
    }
  };
  await waitForAccount(queryClient, decide());
  return start.page;
}

/**
 * An external sign-in leaves the app and comes back at "/", which looks like
 * opening the panel. This mark says that a sign-in without a target page is
 * under way in this tab; it holds no address and is gone after the first read.
 */
const SIGN_IN_MARK = "halvo.sign-in-without-target";

export function markSignInWithoutTarget(): void {
  try {
    window.sessionStorage.setItem(SIGN_IN_MARK, "1");
  } catch {
    // Storage blocked: the sign-in ends at the server list.
  }
}

/** Whether the mark was there; it is removed in any case. */
export function takeSignInMark(): boolean {
  try {
    const marked = window.sessionStorage.getItem(SIGN_IN_MARK) !== null;
    window.sessionStorage.removeItem(SIGN_IN_MARK);
    return marked;
  } catch {
    return false;
  }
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

/** The file of the own console font (features/console/own-font.ts). */
export const consoleFontQueryKey = [...accountQueryKey, "console-font"] as const;

/**
 * Tells the other tabs that this tab saved the account, so an open console or
 * shell there applies the new preferences without a reload. Only a marker is
 * sent; each tab reads the account itself. `font`: the file of the own console
 * font changed, which the account itself does not show.
 */
export function announceAccountChange(change?: { font: boolean }): void {
  const channel = openAccountChannel();
  if (channel === undefined) return;
  try {
    channel.postMessage({ type: ACCOUNT_CHANGED, from: TAB_ID, font: change?.font === true });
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
      if (field(data, "font") !== true) return;
      // An open console keeps the old font until the new one is there.
      queryClient.removeQueries({ queryKey: consoleFontQueryKey, type: "inactive" });
      void queryClient.invalidateQueries({ queryKey: consoleFontQueryKey });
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
