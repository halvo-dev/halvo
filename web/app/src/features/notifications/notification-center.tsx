// SPEC-0013 D13 (TASK-0125, P-UI-16): the notification center in the header.
// A button with the unread count opens a popover with the newest
// notifications (cursor pages), "mark all as read" and per item a link that
// marks it read. Texts come from the catalog in the viewer's language; params
// are shown as text, never as HTML (T-B07).
import { Popover } from "@base-ui/react/popover";
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { type InfiniteData, useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { useRouter } from "@tanstack/react-router";
import { BellIcon, CircleAlertIcon } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { usePortalContainer } from "@/components/layout/portal-container";
import { LoadError } from "@/components/load-error";
import { Button, buttonVariants } from "@/components/ui/button";
import { LoadMoreButton } from "@/components/ui/load-more";
import { Skeleton } from "@/components/ui/skeleton";
import {
  type Notification,
  type NotificationList,
  notificationKeys,
  notificationsQueryOptions,
  safeSpaLink,
} from "@/features/notifications/notification-queries";
import { api, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatDateTime } from "@/lib/format";
import { notificationText } from "@/lib/notification-messages";
import { useDisplayTimeZone } from "@/lib/time-zone";
import { cn } from "@/lib/utils";

/** The badge shows at most this number, then "99+". */
const BADGE_MAX = 99;

export function NotificationCenter() {
  const { t, i18n } = useLingui();
  const container = usePortalContainer();
  const [open, setOpen] = useState(false);
  const triggerRef = useRef<HTMLButtonElement>(null);
  // After following a link the new page's heading takes focus (lib/focus.ts).
  const navigated = useRef(false);
  const queryClient = useQueryClient();
  const query = useInfiniteQuery(notificationsQueryOptions);
  const unread = query.data?.pages[0]?.unread_count ?? 0;
  const number = new Intl.NumberFormat(i18n.locale);
  // D13 polls once a minute: TanStack refetches every loaded page, so the
  // older pages are dropped when the center closes and a poll stays one request.
  useEffect(() => {
    if (open) return;
    queryClient.setQueryData<InfiniteData<NotificationList, string | undefined>>(
      notificationKeys.all,
      (data) =>
        data === undefined || data.pages.length <= 1
          ? data
          : { pages: data.pages.slice(0, 1), pageParams: data.pageParams.slice(0, 1) },
    );
  }, [open, queryClient]);
  const badge = unread > BADGE_MAX ? `${number.format(BADGE_MAX)}+` : number.format(unread);

  return (
    <Popover.Root
      open={open}
      onOpenChange={(next) => {
        if (next) navigated.current = false;
        setOpen(next);
      }}
    >
      <Popover.Trigger
        ref={triggerRef}
        className={cn(
          buttonVariants({ variant: "ghost", size: "icon-lg" }),
          "text-muted-foreground",
        )}
        data-notification-bell=""
        data-unread={unread}
      >
        <span className="relative flex">
          <BellIcon aria-hidden="true" className="size-4.5" />
          {unread > 0 && (
            <span
              aria-hidden="true"
              data-unread-dot=""
              className="absolute -top-[3px] -right-[3px] size-[11px] rounded-full border-2 border-sidebar bg-primary forced-colors:bg-[Highlight]"
            />
          )}
        </span>
        {/* The dot only says that there is something new; the name has the count. */}
        <span className="sr-only">{t`Notifications`}</span>{" "}
        {unread > 0 && (
          <span className="sr-only">
            {badge} {t`unread`}
          </span>
        )}
      </Popover.Trigger>
      <Popover.Portal container={container}>
        <Popover.Positioner className="isolate z-50 outline-none" align="end" sideOffset={4}>
          <Popover.Popup
            // Back to the bell, also when the focused item inside went away;
            // not after following a link, where the new page's heading has focus.
            finalFocus={() => (navigated.current ? false : triggerRef.current)}
            className="flex max-h-[min(var(--available-height),34rem)] w-[min(24rem,calc(100vw-2rem))] flex-col overflow-hidden rounded-lg bg-popover text-sm text-popover-foreground shadow-md ring-1 ring-foreground/10 outline-none data-open:animate-in data-open:fade-in-0 data-closed:animate-out data-closed:fade-out-0 motion-reduce:animate-none"
            data-notification-center=""
          >
            <NotificationPanel
              onNavigate={() => {
                navigated.current = true;
                setOpen(false);
              }}
            />
          </Popover.Popup>
        </Popover.Positioner>
      </Popover.Portal>
    </Popover.Root>
  );
}

function NotificationPanel({ onNavigate }: { onNavigate: () => void }) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const query = useInfiniteQuery(notificationsQueryOptions);
  const [error, setError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const titleRef = useRef<HTMLHeadingElement>(null);
  const listRef = useRef<HTMLUListElement>(null);
  const moreRef = useRef<HTMLButtonElement>(null);
  // The index of the first notification of a requested older page: it takes
  // focus once loaded, so the keyboard continues where the new items start.
  const focusFrom = useRef<number | undefined>(undefined);
  const items = query.data?.pages.flatMap((page) => page.data) ?? [];
  const unread = query.data?.pages[0]?.unread_count ?? 0;

  useEffect(() => {
    const index = focusFrom.current;
    if (index === undefined || items.length <= index) return;
    // The focused "Load older" button goes away with the last page. Base UI
    // then focuses the popup, and again in the next animation frame
    // (restoreFocus "popup"), so the item is focused one frame later or the
    // popup would take the focus back.
    let inner = 0;
    const outer = requestAnimationFrame(() => {
      inner = requestAnimationFrame(() => {
        focusFrom.current = undefined;
        const list = listRef.current;
        const item = list?.children[index];
        if (!(item instanceof HTMLElement)) return;
        // Only when the focus was not moved elsewhere meanwhile.
        const active = document.activeElement;
        const kept = [
          null,
          document.body,
          list?.closest("[data-notification-center]"),
          moreRef.current,
        ];
        if (!kept.includes(active)) return;
        (item.querySelector<HTMLElement>("button") ?? item).focus();
      });
    });
    return () => {
      cancelAnimationFrame(outer);
      cancelAnimationFrame(inner);
    };
  }, [items.length]);

  // aria-disabled, not disabled, while pending: a disabled button drops focus,
  // which would close the popover.
  async function markAllRead() {
    if (pending) return;
    setPending(true);
    setError(undefined);
    try {
      await unwrap(api.POST("/api/client/notifications/read-all"));
      // The button goes away with the last unread one: focus stays in the panel.
      titleRef.current?.focus();
      await queryClient.invalidateQueries({ queryKey: notificationKeys.all });
    } catch (failure) {
      setError(failureText(i18n, failure, t`The notifications could not be marked as read.`));
    } finally {
      setPending(false);
    }
  }

  return (
    <>
      <div className="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-3">
        <Popover.Title
          ref={titleRef}
          tabIndex={-1}
          className="text-base font-semibold outline-none"
        >
          <Trans>Notifications</Trans>
        </Popover.Title>
        {unread > 0 && (
          <Button
            size="wrap"
            variant="outline"
            aria-busy={pending}
            aria-disabled={pending}
            onClick={() => void markAllRead()}
          >
            <Trans>Mark all as read</Trans>
          </Button>
        )}
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto">
        {error !== undefined && (
          <p role="alert" className="flex items-start gap-2 px-4 py-3 text-destructive">
            <CircleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
            <span className="min-w-0 break-words">{error}</span>
          </p>
        )}
        {query.isPending ? (
          <div aria-busy="true" className="flex flex-col gap-2 p-4">
            <p role="status" className="sr-only">
              {t`Loading the notifications…`}
            </p>
            <Skeleton className="h-12 w-full" />
            <Skeleton className="h-12 w-full" />
          </div>
        ) : query.isError ? (
          <LoadError
            compact
            className="p-4"
            title={t`The notifications could not be loaded.`}
            error={query.error}
            fallback={t`The notifications could not be loaded.`}
            onRetry={() => query.refetch()}
          />
        ) : items.length === 0 ? (
          <p className="p-4 text-muted-foreground">
            <Trans>No notifications yet.</Trans>
          </p>
        ) : (
          <>
            <ul ref={listRef} className="divide-y">
              {items.map((item) => (
                <NotificationItem
                  key={item.id}
                  item={item}
                  onNavigate={onNavigate}
                  onError={setError}
                />
              ))}
            </ul>
            {query.hasNextPage && (
              <div className="border-t p-3">
                <LoadMoreButton
                  ref={moreRef}
                  className="w-full"
                  pending={query.isFetchingNextPage}
                  onLoad={() => {
                    focusFrom.current = items.length;
                    void query.fetchNextPage().then((result) => {
                      if (result.isError) focusFrom.current = undefined;
                    });
                  }}
                >
                  <Trans>Load older notifications</Trans>
                </LoadMoreButton>
              </div>
            )}
          </>
        )}
      </div>
      <p className="sr-only" aria-live="polite">
        {unread > 0 && (
          <Plural value={unread} one="# unread notification" other="# unread notifications" />
        )}
      </p>
    </>
  );
}

function NotificationItem({
  item,
  onNavigate,
  onError,
}: {
  item: Notification;
  onNavigate: () => void;
  onError: (error: string | undefined) => void;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const router = useRouter();
  const timeZone = useDisplayTimeZone();
  const text = notificationText(i18n, item.kind, item.params);
  const when = formatDateTime(item.created_at, i18n.locale, timeZone);
  const link = safeSpaLink(item.link);
  const unread = item.read_at === null;

  async function markRead(): Promise<void> {
    if (!unread) return;
    try {
      await unwrap(api.POST("/api/client/notifications/read", { body: { ids: [item.id] } }));
      await queryClient.invalidateQueries({ queryKey: notificationKeys.all });
    } catch (failure) {
      onError(failureText(i18n, failure, t`The notification could not be marked as read.`));
    }
  }

  async function open() {
    onError(undefined);
    await markRead();
    if (link !== undefined) {
      onNavigate();
      // A relative SPA path (checked above), pushed as a URL path of this app.
      void router.navigate({ href: link });
    }
  }

  const body = (
    <>
      <span className="flex min-w-0 items-start gap-2">
        <span
          aria-hidden="true"
          className={cn(
            "mt-1.5 size-2 shrink-0 rounded-full",
            unread ? "bg-primary forced-colors:bg-[Highlight]" : "bg-transparent",
          )}
        />
        <span className="min-w-0 break-words">
          {unread && <span className="sr-only">{t`Unread:`} </span>}
          {text}
        </span>
      </span>
      <span className="pl-4 text-xs text-muted-foreground">{when}</span>
    </>
  );

  return (
    // tabIndex -1: an item without a button still takes the focus after
    // "Load older notifications" (NotificationPanel).
    <li
      data-notification={item.id}
      data-kind={item.kind}
      data-unread={unread}
      tabIndex={-1}
      className="outline-none focus-visible:outline-2 focus-visible:outline-solid focus-visible:-outline-offset-2 focus-visible:outline-ring"
    >
      {link !== undefined || unread ? (
        <button
          type="button"
          className={cn(
            "flex min-h-12 w-full flex-col items-start gap-1 px-4 py-3 text-left hover:bg-accent focus-visible:bg-accent focus-visible:outline-2 focus-visible:outline-solid focus-visible:-outline-offset-2 focus-visible:outline-ring",
            unread && "font-medium",
          )}
          onClick={() => void open()}
        >
          {body}
          {link === undefined && <span className="sr-only">{t`(marks it as read)`}</span>}
        </button>
      ) : (
        <div className="flex flex-col items-start gap-1 px-4 py-3">{body}</div>
      )}
    </li>
  );
}
