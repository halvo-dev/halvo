import { useSyncExternalStore } from "react";
import { getDisplayTimeZone, subscribeDisplayTimeZone } from "@/lib/format";

/**
 * The account's time zone for `formatDateTime` (SPEC-0013 D16), re-rendering
 * when it changes. Surfaces that stay mounted across a change (the app
 * shell's notifications and banners) pass it explicitly; pages read the
 * current zone on render.
 */
export function useDisplayTimeZone(): string | undefined {
  return useSyncExternalStore(subscribeDisplayTimeZone, getDisplayTimeZone, getDisplayTimeZone);
}
