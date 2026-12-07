// TASK-0253: the information architecture of the main navigation. The admin
// entries live in a few named, collapsible groups; which ones are shown is
// decided by the same permission checks as before (hidden only, S-01). This
// module is pure apart from the storage helpers, so grouping, filtering and
// persistence are unit tested without rendering the shell.

/** Every route the main navigation links to. */
export type NavPath =
  | "/admin"
  | "/servers"
  | "/admin/servers"
  | "/admin/transfers"
  | "/admin/nodes"
  | "/admin/mounts"
  | "/admin/eggs"
  | "/admin/backups"
  | "/admin/database-hosts"
  | "/admin/users"
  | "/admin/roles"
  | "/admin/webhooks"
  | "/admin/activity"
  | "/admin/api-keys"
  | "/admin/identity-providers"
  | "/admin/health"
  | "/admin/logs"
  | "/admin/settings"
  | "/admin/updates";

export type NavGroupId = "servers" | "infrastructure" | "access" | "system";

/** The groups in display order. */
export const NAV_GROUP_IDS: readonly NavGroupId[] = [
  "servers",
  "infrastructure",
  "access",
  "system",
];

/** An entry before filtering: its link, its group (none = top level) and whether it is allowed. */
export interface NavCandidate<E> {
  group?: NavGroupId;
  allowed: boolean;
  entry: E;
}

export interface NavSection<E> {
  /** `undefined` for the ungrouped entries at the top (Dashboard, Servers). */
  id: NavGroupId | undefined;
  entries: E[];
}

/**
 * The permitted entries in display order: first the ungrouped ones, then
 * every group that keeps at least one entry. A group whose entries are all
 * forbidden is left out entirely, so a non-admin sees no empty headings.
 */
export function groupNavEntries<E>(candidates: readonly NavCandidate<E>[]): NavSection<E>[] {
  const top: E[] = [];
  const grouped = new Map<NavGroupId, E[]>();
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
  for (const id of NAV_GROUP_IDS) {
    const entries = grouped.get(id);
    if (entries !== undefined && entries.length > 0) sections.push({ id, entries });
  }
  return sections;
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

/** The group holding the entry of `pathname`, if any. */
export function activeGroupOf(
  sections: readonly NavSection<{ to: string; exact?: boolean }>[],
  pathname: string,
): NavGroupId | undefined {
  for (const section of sections) {
    if (section.id === undefined) continue;
    if (section.entries.some((entry) => pathMatches(pathname, entry.to, entry.exact === true))) {
      return section.id;
    }
  }
  return undefined;
}

export type GroupState = Partial<Record<NavGroupId, boolean>>;

/**
 * Until this browser stores a choice, every group is closed: the sidebar
 * shows Dashboard, Servers and four headings. The group of the current page
 * opens on its own (see `useGroupState`), and what the user opens or closes
 * is remembered.
 */
export const DEFAULT_OPEN_GROUPS: GroupState = {};

export const GROUP_STATE_KEY = "halvo.nav.groups";

/**
 * The open/closed state stored in this browser. Anything unreadable (blocked
 * storage, a broken or foreign value) yields the defaults; unknown keys and
 * non-boolean values are dropped.
 */
export function readGroupState(storage: Pick<Storage, "getItem"> | undefined): GroupState {
  try {
    const raw = storage?.getItem(GROUP_STATE_KEY);
    if (raw === null || raw === undefined) return { ...DEFAULT_OPEN_GROUPS };
    const parsed: unknown = JSON.parse(raw);
    if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
      return { ...DEFAULT_OPEN_GROUPS };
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
    return { ...DEFAULT_OPEN_GROUPS };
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

/** Whether group `id` is shown open: its stored state, else closed. */
export function isGroupOpen(state: GroupState, id: NavGroupId): boolean {
  return state[id] === true;
}
