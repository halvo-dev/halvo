import { useRouter } from "@tanstack/react-router";
import { useEffect, useState } from "react";

/** `PasswordResetConfirm.token` and `AccountSetupRequest.token`: 1 to 128 characters. */
export const TOKEN_MAX_LENGTH = 128;

/**
 * The one-time token of a reset or setup link, read only from the fragment
 * (`#token=…`): a fragment is never sent to a server, a proxy or in a Referer.
 * A `?token=…` in the query is refused (it already reached the server's and
 * proxies' logs), so such a link counts as broken. A missing or malformed
 * token is `undefined`.
 */
export function tokenFromHash(hash: string): string | undefined {
  const value = new URLSearchParams(hash.replace(/^#/, "")).get("token");
  if (value === null || value.length === 0 || value.length > TOKEN_MAX_LENGTH) return undefined;
  // Whitespace or U+0000 never occur in a token (D59); such a link was mangled.
  if (/\s/u.test(value) || value.includes("\u0000")) return undefined;
  return value;
}

/**
 * Reads the link token once and removes the fragment and query from the
 * address bar right away (the session history entry is replaced), so the
 * token does not stay in the back/forward history or a bookmark of the page. The
 * token lives only in this component's memory and the single request; it is
 * never put into storage, the query cache or a log (T-B07, S-13).
 */
export function useUrlToken(): string | undefined {
  const router = useRouter();
  const [token] = useState(() => tokenFromHash(router.state.location.hash));
  useEffect(() => {
    const { hash, searchStr, pathname } = router.state.location;
    if (hash === "" && searchStr === "") return;
    router.history.replace(pathname);
  }, [router]);
  return token;
}
