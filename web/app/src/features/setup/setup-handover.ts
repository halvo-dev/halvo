// The D35 handover of the setup session to the ACME domain origin (SPEC-0012
// D35, D45(7); TASK-0118, T-B07): the instance step answers
// `https://<domain>/setup#token=…`. The `/setup` route reads the token from
// the fragment before anything else runs and replaces the history entry
// (the fragment and any query leave the address bar, the back/forward
// history and a bookmark) before the page sends its first request. The
// token then lives only in this module's memory until the handover request
// settles; it is never stored, logged or put into the query cache. A token in
// the query (`?token=`) already reached the server's and proxies' logs and is
// refused.
import { tokenFromHash } from "@/features/auth/url-token";

/** `SetupHandover.token`: 32–128 characters of base64url. */
const HANDOVER_TOKEN = /^[A-Za-z0-9_-]{32,128}$/;

let pending: string | undefined;
let refusedQueryToken = false;

export interface SetupUrl {
  /** The address carried a fragment or a query that must leave the address bar. */
  strip: boolean;
}

/**
 * Takes the handover token out of the setup URL. Returns whether the URL
 * must be replaced (it carried a fragment or a query); the caller replaces
 * the history entry right away.
 */
export function takeSetupUrlToken(hash: string, search: string): SetupUrl {
  const query = new URLSearchParams(search.replace(/^\?/, ""));
  if (query.has("token")) {
    // D45(7): a query token counts as a broken link; it is not used.
    refusedQueryToken = true;
    pending = undefined;
  } else if (hash !== "" && hash !== "#") {
    const token = tokenFromHash(hash.startsWith("#") ? hash : `#${hash}`);
    pending = token !== undefined && HANDOVER_TOKEN.test(token) ? token : undefined;
    refusedQueryToken = false;
  }
  return { strip: (hash !== "" && hash !== "#") || (search !== "" && search !== "?") };
}

/** The handover token waiting to be posted, if any. */
export function pendingHandoverToken(): string | undefined {
  return pending;
}

/** Forgets the token once its single request settled (it is single use either way). */
export function clearHandoverToken(): void {
  pending = undefined;
}

/** The last setup URL carried `?token=`; the page says the link is broken. */
export function queryTokenRefused(): boolean {
  return refusedQueryToken;
}

export function clearQueryTokenRefusal(): void {
  refusedQueryToken = false;
}
