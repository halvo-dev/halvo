// TASK-0587 (F2-UI-05, patterns.md "Filters and search"): the ownership tab and
// the text search of `/servers` live in the URL (`?ownership=&q=`), so a
// filtered list can be linked and survives a reload. A malformed value is
// dropped, never passed on. The route's `validateSearch` stays in the entry
// chunk, so this module has no runtime imports (audit WEB-10).

/** `listServers`' `ownership` without its default `all` (absent in the URL). */
export type ServerOwnershipFilter = "owner" | "others";

export const SERVER_OWNERSHIP_FILTERS: readonly ServerOwnershipFilter[] = ["owner", "others"];

/** The contract's `search` bounds (`listServers`: 1 to 128 characters). */
export const SERVER_SEARCH_MAX_LENGTH = 128;

export interface ServerListSearch {
  /** The applied text search. */
  q?: string | undefined;
  /** Absent: every visible server (the contract's `all`). */
  ownership?: ServerOwnershipFilter | undefined;
}

/**
 * Every key is always set (undefined when absent): a raw value the check
 * refused must not pass through from the parent's unvalidated search.
 */
export function parseServerListSearch(search: Record<string, unknown>): ServerListSearch {
  const text = typeof search.q === "string" ? search.q.trim() : "";
  return {
    q: text !== "" && text.length <= SERVER_SEARCH_MAX_LENGTH ? text : undefined,
    ownership: SERVER_OWNERSHIP_FILTERS.find((value) => value === search.ownership),
  };
}

/** The set keys of the search, for the URL (no empty `?q=`). */
export function compactServerListSearch(search: ServerListSearch): ServerListSearch {
  return {
    ...(search.q !== undefined && search.q !== "" ? { q: search.q } : {}),
    ...(search.ownership !== undefined ? { ownership: search.ownership } : {}),
  };
}

/** Whether the tab or the text search narrows the list. */
export function isServerListFiltered(search: ServerListSearch): boolean {
  return Object.keys(compactServerListSearch(search)).length > 0;
}
