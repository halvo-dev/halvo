// TASK-0321 (patterns.md "Filters and search"): the search and every filter
// of /admin/servers live in the URL, so a filtered list can be linked and
// survives a reload. A malformed value is dropped, never passed on.
import {
  ADMIN_SERVER_STATES,
  type AdminServerStateFilter,
} from "@/features/admin-servers/admin-queries";

export interface AdminServerSearch {
  /** The applied text search. */
  q?: string | undefined;
  /** A user ID (audit J-13). */
  owner?: string | undefined;
  /** A node ID. */
  node?: string | undefined;
  /** An egg ID. */
  egg?: string | undefined;
  state?: AdminServerStateFilter | undefined;
}

const ID = {
  owner: /^usr_[0-9a-z]{26}$/,
  node: /^node_[0-9a-z]{26}$/,
  egg: /^egg_[0-9a-z]{26}$/,
} as const;

/**
 * Every key is always set (undefined when absent): a raw value the check
 * refused must not pass through from the parent's unvalidated search.
 */
export function validateAdminServerSearch(search: Record<string, unknown>): AdminServerSearch {
  const id = (key: keyof typeof ID): string | undefined => {
    const value = search[key];
    return typeof value === "string" && ID[key].test(value) ? value : undefined;
  };
  return {
    q: typeof search.q === "string" && search.q.trim() !== "" ? search.q.trim() : undefined,
    owner: id("owner"),
    node: id("node"),
    egg: id("egg"),
    state: ADMIN_SERVER_STATES.find((state) => state === search.state),
  };
}

const KEYS = ["q", "owner", "node", "egg", "state"] as const;

/** The known keys of the search without the empty ones, for the URL. */
export function compactAdminServerSearch(search: AdminServerSearch): AdminServerSearch {
  const out: AdminServerSearch = {};
  for (const key of KEYS) {
    const value = search[key];
    if (value !== undefined && value !== "") Object.assign(out, { [key]: value });
  }
  return out;
}

/** Whether any filter or the text search narrows the list (other URL keys do not). */
export function isFiltered(search: AdminServerSearch): boolean {
  return Object.keys(compactAdminServerSearch(search)).length > 0;
}
