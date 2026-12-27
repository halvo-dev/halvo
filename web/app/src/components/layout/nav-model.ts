// TASK-0253: the information architecture of the main navigation. The admin
// entries live in a few named, collapsible groups; which ones are shown is
// decided by the same permission checks as before (hidden only, S-01). This
// module is pure apart from the storage helpers, so grouping, filtering and
// persistence are unit tested without rendering the shell.

/** Every route the main navigation links to. */
export const NAV_PATHS = [
  "/admin",
  "/servers",
  "/admin/servers",
  "/admin/transfers",
  "/admin/nodes",
  "/admin/mounts",
  "/admin/eggs",
  "/admin/backups",
  "/admin/backups/targets",
  "/admin/database-hosts",
  "/admin/users",
  "/admin/roles",
  "/admin/webhooks",
  "/admin/activity",
  "/admin/api-keys",
  "/admin/identity-providers",
  "/admin/health",
  "/admin/logs",
  "/admin/settings",
  "/admin/updates",
] as const;

export type NavPath = (typeof NAV_PATHS)[number];

/** Pages that belong to an entry without lying below its path. */
const PAGES_ELSEWHERE: Readonly<Record<string, readonly string[]>> = {
  "/admin/eggs": ["/admin/egg-index"],
};

export type NavGroupId = "infrastructure" | "management" | "access" | "system";

/** The groups in display order. */
export const NAV_GROUP_IDS: readonly NavGroupId[] = [
  "infrastructure",
  "management",
  "access",
  "system",
];

/** Where an entry sits: a collapsible group, or the foot of the sidebar that is always visible. */
export type NavPlace = NavGroupId | "foot";

/** An entry before filtering: its link, its place (none = top level) and whether it is allowed. */
export interface NavCandidate<E> {
  group?: NavPlace;
  allowed: boolean;
  entry: E;
}

export interface NavSection<E> {
  /** `undefined` for the ungrouped entries at the top (Dashboard, Servers, …). */
  id: NavPlace | undefined;
  entries: E[];
}

/**
 * The permitted entries in display order: first the ungrouped ones, then
 * every group that keeps at least one entry, then the foot (Settings). A group whose entries are all
 * forbidden is left out entirely, so a non-admin sees no empty headings.
 */
export function groupNavEntries<E>(candidates: readonly NavCandidate<E>[]): NavSection<E>[] {
  const top: E[] = [];
  const grouped = new Map<NavPlace, E[]>();
  for (const candidate of candidates) {
    if (!candidate.allowed) continue;
    if (candidate.group === undefined) {
      top.push(candidate.entry);
      continue;
    }
    const list = grouped.get(candidate.group) ?? [];
    list.push(candidate.entry);
    grouped.set(candidate.group, list);
  }
  const sections: NavSection<E>[] = [];
  if (top.length > 0) sections.push({ id: undefined, entries: top });
  for (const id of [...NAV_GROUP_IDS, "foot"] as const) {
    const entries = grouped.get(id);
    if (entries !== undefined && entries.length > 0) sections.push({ id, entries });
  }
  return sections;
}

export type NavLayout = "sidebar" | "top" | "mixed";

/**
 * Where the sections stand in the wanted layout; every entry has one place.
 * `mixed`: the everyday pages in the bar, the admin groups and Settings in the
 * sidebar. Without an admin group that sidebar would be empty, so the bar
 * takes everything (`top`).
 */
export function splitNavigation<E>(
  sections: readonly NavSection<E>[],
  wanted: NavLayout,
): { layout: NavLayout; bar: E[]; side: NavSection<E>[] } {
  const hasGroups = sections.some(({ id }) => id !== undefined && id !== "foot");
  const layout = wanted === "mixed" && !hasGroups ? "top" : wanted;
  if (layout === "sidebar") return { layout, bar: [], side: [...sections] };
  if (layout === "top") {
    return { layout, bar: sections.flatMap((section) => section.entries), side: [] };
  }
  return {
    layout,
    bar: sections.filter(({ id }) => id === undefined).flatMap((section) => section.entries),
    side: sections.filter(({ id }) => id !== undefined),
  };
}

/**
 * Whether `pathname` belongs to the entry `to`: the path itself, or (unless
 * `exact`) a page below it. `/admin` (the dashboard) is exact, so it never
 * claims the admin pages.
 */
export function pathMatches(pathname: string, to: string, exact = false): boolean {
  const path = pathname.length > 1 ? pathname.replace(/\/+$/, "") : pathname;
  if (path === to) return true;
  return !exact && path.startsWith(`${to}/`);
}

/** Whether `pathname` is a page of the entry that lies outside its path (the egg index). */
export function isPageElsewhere(pathname: string, to: string): boolean {
  return (PAGES_ELSEWHERE[to] ?? []).some((path) => pathMatches(pathname, path));
}

/** Whether `pathname` belongs to the entry: its own pages and the ones that lie elsewhere. */
export function belongsTo(pathname: string, entry: { to: string; exact?: boolean }): boolean {
  return (
    pathMatches(pathname, entry.to, entry.exact === true) || isPageElsewhere(pathname, entry.to)
  );
}

/** The group holding the entry of `pathname`, if any. */
export function activeGroupOf(
  sections: readonly NavSection<{ to: string; exact?: boolean }>[],
  pathname: string,
): NavGroupId | undefined {
  for (const section of sections) {
    if (section.id === undefined || section.id === "foot") continue;
    if (section.entries.some((entry) => belongsTo(pathname, entry))) {
      return section.id;
    }
  }
  return undefined;
}

export type GroupState = Partial<Record<NavGroupId, boolean>>;

/**
 * Until this browser stores a choice, the everyday admin groups are open and
 * the rarely used ones are folded. The group of the current page opens on its
 * own (see `useGroupState`), and what the user opens or closes is remembered.
 */
export const DEFAULT_OPEN_GROUPS: Readonly<Record<NavGroupId, boolean>> = {
  infrastructure: true,
  management: true,
  access: false,
  system: false,
};

export const GROUP_STATE_KEY = "halvo.nav.groups";

/**
 * The choices stored in this browser; `isGroupOpen` adds the defaults.
 * Anything unreadable (blocked storage, a broken or foreign value) yields
 * none; unknown keys and non-boolean values are dropped.
 */
export function readGroupState(storage: Pick<Storage, "getItem"> | undefined): GroupState {
  try {
    const raw = storage?.getItem(GROUP_STATE_KEY);
    if (raw === null || raw === undefined) return {};
    const parsed: unknown = JSON.parse(raw);
    if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
      return {};
    }
    const state: GroupState = {};
    for (const id of NAV_GROUP_IDS) {
      const value: unknown = Object.hasOwn(parsed, id)
        ? (parsed as Record<string, unknown>)[id]
        : undefined;
      if (typeof value === "boolean") state[id] = value;
    }
    return state;
  } catch {
    return {};
  }
}

/** Stores `state`; a blocked or full storage only loses the convenience. */
export function writeGroupState(
  storage: Pick<Storage, "setItem"> | undefined,
  state: GroupState,
): void {
  try {
    storage?.setItem(GROUP_STATE_KEY, JSON.stringify(state));
  } catch {
    // Private mode or quota: the groups still work, they just reset next time.
  }
}

/** `window.localStorage`, or `undefined` where even touching it throws. */
export function browserStorage(): Storage | undefined {
  try {
    return typeof window === "undefined" ? undefined : window.localStorage;
  } catch {
    return undefined;
  }
}

/** Whether group `id` is shown open: its stored state, else its default. */
export function isGroupOpen(state: GroupState, id: NavGroupId): boolean {
  return state[id] ?? DEFAULT_OPEN_GROUPS[id];
}

export const SIDEBAR_HIDDEN_KEY = "halvo.nav.sidebar-hidden";

/** Whether this browser hides the desktop sidebar (the button in the header). */
export function readSidebarHidden(storage: Pick<Storage, "getItem"> | undefined): boolean {
  try {
    return storage?.getItem(SIDEBAR_HIDDEN_KEY) === "true";
  } catch {
    return false;
  }
}

/** Stores the choice; a blocked or full storage only loses the convenience. */
export function writeSidebarHidden(
  storage: Pick<Storage, "setItem"> | undefined,
  hidden: boolean,
): void {
  try {
    storage?.setItem(SIDEBAR_HIDDEN_KEY, String(hidden));
  } catch {
    // The button still works, the sidebar just comes back next time.
  }
}

/**
 * The label of the entry `pathname` belongs to, for the page context in the
 * header. The longest matching path wins.
 */
export function entryLabelOf(
  entries: readonly { to: string; label: string; exact?: boolean }[],
  pathname: string,
): string | undefined {
  let best: { to: string; label: string } | undefined;
  for (const entry of entries) {
    if (!belongsTo(pathname, entry)) continue;
    if (best === undefined || entry.to.length > best.to.length) best = entry;
  }
  return best?.label;
}
