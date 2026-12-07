import { useRouter } from "@tanstack/react-router";
import { useEffect, useState } from "react";

/**
 * The outcome code a panel redirect put into the fragment, e.g. the OAuth
 * callback's `#error=oauth_failed` (SPEC-0009 D14, D63: identical for every
 * reason). It is read once and removed from the address bar, so a reload or
 * a bookmark does not show it again. Only the known codes are kept.
 */
export function useFragmentError<Code extends string>(known: readonly Code[]): Code | undefined {
  const router = useRouter();
  const [code] = useState<Code | undefined>(() => {
    const value = new URLSearchParams(router.state.location.hash.replace(/^#/, "")).get("error");
    return known.find((candidate) => candidate === value);
  });
  useEffect(() => {
    const { hash, pathname, searchStr } = router.state.location;
    if (hash === "") return;
    router.history.replace(`${pathname}${searchStr}`);
  }, [router]);
  return code;
}
