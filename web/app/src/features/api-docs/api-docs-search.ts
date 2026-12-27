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

export function parseApiDocsSearch(search: Record<string, unknown>): ApiDocsSearch {
  const out: ApiDocsSearch = {};
  if (search.api === "application") out.api = "application";
  if (typeof search.area === "string" && /^[a-z]{1,32}$/.test(search.area)) out.area = search.area;
  // A search for a status code or a number arrives as a number.
  const q = typeof search.q === "number" ? String(search.q) : search.q;
  if (typeof q === "string" && q.trim() !== "") out.q = q.trim().slice(0, 100);
  if (typeof search.op === "string" && /^[A-Za-z0-9]{1,64}$/.test(search.op)) out.op = search.op;
  return out;
}
