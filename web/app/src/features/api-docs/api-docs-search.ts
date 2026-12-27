// TASK-0591: the state of the API documentation page in its address. Without
// any UI, so that the router can check an address before the page is loaded.

export type ApiSurface = "client" | "application";

export interface ApiDocsSearch {
  /** The API that is shown; the client API without it. */
  api?: "application" | undefined;
  area?: string | undefined;
  q?: string | undefined;
  /** The operation a link points at. */
  op?: string | undefined;
}

/**
 * Every key is in the result: the router lays it over the raw address, so a
 * value that is only left out would reach the page as it was typed.
 */
export function parseApiDocsSearch(search: Record<string, unknown>): ApiDocsSearch {
  const { api, area, op } = search;
  // The router reads `?q=404` as a number and `?q=true` as a boolean.
  const q = ["number", "boolean"].includes(typeof search.q) ? String(search.q) : search.q;
  const text = typeof q === "string" ? q.trim().slice(0, 100) : "";
  return {
    api: api === "application" ? api : undefined,
    area: typeof area === "string" && /^[a-z]{1,32}$/.test(area) ? area : undefined,
    q: text === "" ? undefined : text,
    op: typeof op === "string" && /^[A-Za-z0-9]{1,64}$/.test(op) ? op : undefined,
  };
}
