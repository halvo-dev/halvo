// SPEC-0013 D13, D14 (TASK-0125, P-UI-16): the caller's in-app notifications
// and banners. The SPA polls both every 60 s and when the window regains
// focus; texts are rendered from the catalog (lib/notification-messages.ts).
import { infiniteQueryOptions, queryOptions } from "@tanstack/react-query";
import { api, type Schemas, unwrap } from "@/lib/api";

export type Notification = Schemas["Notification"];
export type NotificationList = Schemas["NotificationList"];
export type Banner = Schemas["Banner"];
export type AdminBanner = Schemas["AdminBanner"];

/** D13: the SPA polls every 60 s and on focus. */
export const NOTIFICATION_POLL_MS = 60_000;
/** One page of the notification center. */
export const NOTIFICATION_PAGE_SIZE = 20;

export const notificationKeys = {
  all: ["notifications"] as const,
  banners: ["banners"] as const,
  adminBanners: ["admin", "settings", "banners"] as const,
};

export const notificationsQueryOptions = infiniteQueryOptions({
  queryKey: notificationKeys.all,
  queryFn: ({ pageParam }: { pageParam: string | undefined }) =>
    unwrap(
      api.GET("/api/client/notifications", {
        params: {
          query: {
            limit: NOTIFICATION_PAGE_SIZE,
            ...(pageParam !== undefined ? { cursor: pageParam } : {}),
          },
        },
      }),
    ),
  initialPageParam: undefined as string | undefined,
  getNextPageParam: (last: NotificationList) => last.next_cursor ?? undefined,
  refetchInterval: NOTIFICATION_POLL_MS,
  refetchOnWindowFocus: true,
  retry: false,
});

export const bannersQueryOptions = queryOptions({
  queryKey: notificationKeys.banners,
  queryFn: () => unwrap(api.GET("/api/client/banners")),
  refetchInterval: NOTIFICATION_POLL_MS,
  refetchOnWindowFocus: true,
  retry: false,
});

export const adminBannersQueryOptions = queryOptions({
  queryKey: notificationKeys.adminBanners,
  queryFn: () => unwrap(api.GET("/api/application/settings/banners")),
  retry: false,
});

/**
 * A notification or banner link the SPA follows: a relative SPA path only
 * (SpaLink, SPEC-0009 D80). Anything else (an absolute URL, a protocol-
 * relative one, a query, a fragment, a dot segment, a backslash) is ignored,
 * so a link never leaves the app or carries a token.
 */
export function safeSpaLink(link: string | null | undefined): string | undefined {
  if (link === null || link === undefined) return undefined;
  if (!/^\/(?!\/)[^?#\\\s]*$/.test(link)) return undefined;
  for (const segment of link.split("/")) {
    let decoded: string;
    try {
      decoded = decodeURIComponent(segment);
    } catch {
      return undefined;
    }
    if (decoded === "." || decoded === ".." || decoded.includes("/")) return undefined;
  }
  return link;
}
