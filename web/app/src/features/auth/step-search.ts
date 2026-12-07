/** `?next=` of the sign-in pages, kept as given; only `safeNext` decides whether it is used. */
export function nextSearch(search: Record<string, unknown>): { next?: string } {
  return typeof search.next === "string" ? { next: search.next } : {};
}
