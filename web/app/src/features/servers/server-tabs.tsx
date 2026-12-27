import { Trans, useLingui } from "@lingui/react/macro";
import { Link, useRouterState } from "@tanstack/react-router";
import { CheckIcon, ChevronDownIcon } from "lucide-react";
import { type ReactElement, type ReactNode, useEffect, useRef, useState } from "react";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuLinkItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import type { Server } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

// An underline tab bar (Linear/Vercel pattern): the active tab is marked by a
// 2 px accent bar on the bar's own border and by weight, not by a filled pill.
const tabClass =
  "relative inline-flex min-h-10 min-w-6 shrink-0 snap-start items-center whitespace-nowrap rounded-t-md px-1 py-2 text-sm pointer-coarse:min-h-11 font-medium text-muted-foreground transition-colors after:absolute after:inset-x-0 after:bottom-0 after:h-0.5 after:rounded-full after:bg-transparent after:transition-colors hover:text-foreground hover:after:bg-border-strong focus-visible:outline-offset-[-2px] data-[status=active]:text-primary data-[status=active]:after:bg-primary forced-colors:data-[status=active]:after:bg-[Highlight]";

type TabKey =
  | "overview"
  | "files"
  | "backups"
  | "schedules"
  | "databases"
  | "network"
  | "subusers"
  | "mounts"
  | "startup"
  | "activity"
  | "webhooks"
  | "settings";

/** What the row or the menu adds to a section's link. */
interface LinkExtras {
  className?: string;
  children?: ReactNode;
  "aria-current"?: "page";
}

/** At most this many entries in the row on desktop, "More" included (TASK-0435 AC-03). */
export const MAX_VISIBLE_TABS = 7;

/**
 * TASK-0435 AC-03: the sections people open every day stay in the row; the
 * ones set up once or checked now and then (databases, network, subusers,
 * mounts, activity, webhooks) fold into "More" when the row would hold more
 * than seven entries. A viewer with fewer sections sees them all in the row.
 */
const SECONDARY: ReadonlySet<TabKey> = new Set([
  "databases",
  "network",
  "subusers",
  "mounts",
  "activity",
  "webhooks",
]);

/**
 * The sections of a server page. Tabs are hidden by the caller's
 * `effective_permissions` only; the panel decides access (S-01). While the
 * server loads every tab is shown, so the layout does not jump.
 */
export function ServerTabs({ serverId, server }: { serverId: string; server: Server | undefined }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  // Only the open secondary section (or none): the row re-renders when that
  // changes, not on every navigation (a re-render while the session is being
  // cleared on a 401 would read it again).
  const openSection = useRouterState({
    select: (state) => {
      const prefix = `/servers/${serverId}/`;
      const path = state.location.pathname;
      if (!path.startsWith(prefix)) return null;
      const section = path.slice(prefix.length).split("/")[0] ?? "";
      return SECONDARY.has(section as TabKey) ? section : null;
    },
  });
  const can = (permission: Parameters<typeof canPerform>[1]) =>
    server === undefined || canPerform(user, permission, server);
  // A subuser always sees the subusers section: it lists their own
  // membership with "leave", even without server.subusers.read (D16).
  const showSubusers =
    server === undefined ||
    canPerform(user, "server.subusers.read", server) ||
    (server.subuser_id ?? null) !== null;
  // TASK-0435: an admin finds the admin sections (details, install, lifecycle)
  // under Settings, so the tab shows for them too.
  // An admin reaches the admin sections of a tab even without the owner's
  // key for it (a delegated node admin has no server.* keys at all).
  const adminRead = server !== undefined && canPerform(user, "admin.servers.read", server);
  const showSettings =
    can("server.settings.rename") ||
    can("server.settings.change_icon") ||
    can("server.settings.reinstall") ||
    adminRead;
  const params = { serverId };
  const tabs: {
    key: TabKey;
    label: string;
    link: (props: LinkExtras) => ReactElement;
    shown: boolean;
  }[] = [
    {
      key: "overview",
      label: t`Overview`,
      shown: true,
      link: (props) => (
        <Link
          {...props}
          to="/servers/$serverId"
          params={params}
          activeOptions={{ exact: true, includeSearch: false }}
        />
      ),
    },
    {
      key: "files",
      label: t`Files`,
      shown: can("server.files.read"),
      link: (props) => (
        <Link
          {...props}
          to="/servers/$serverId/files"
          params={params}
          search={{ path: "." }}
          activeOptions={{ includeSearch: false }}
        />
      ),
    },
    {
      key: "backups",
      label: t`Backups`,
      shown: can("server.backups.read") || adminRead,
      link: (props) => <Link {...props} to="/servers/$serverId/backups" params={params} />,
    },
    {
      key: "schedules",
      label: t`Schedules`,
      shown: can("server.schedules.read"),
      link: (props) => <Link {...props} to="/servers/$serverId/schedules" params={params} />,
    },
    {
      key: "databases",
      label: t`Databases`,
      shown: can("server.databases.read") || adminRead,
      link: (props) => <Link {...props} to="/servers/$serverId/databases" params={params} />,
    },
    {
      key: "network",
      label: t`Network`,
      shown:
        can("server.allocations.read") ||
        (server !== undefined && canPerform(user, "admin.servers.allocations", server)),
      link: (props) => <Link {...props} to="/servers/$serverId/network" params={params} />,
    },
    {
      key: "subusers",
      label: t`Subusers`,
      shown: showSubusers,
      link: (props) => <Link {...props} to="/servers/$serverId/subusers" params={params} />,
    },
    // SPEC-0011 (TASK-0109, P-UI-12): every reader sees the server's mounts.
    {
      key: "mounts",
      label: t`Mounts`,
      shown: can("server.details.read") || adminRead,
      link: (props) => <Link {...props} to="/servers/$serverId/mounts" params={params} />,
    },
    {
      key: "startup",
      // TASK-0435: "Starteinstellungen" in German, so it never reads like the "Start" button.
      label: t({ message: "Startup", context: "server tab" }),
      shown: can("server.startup.read") || adminRead,
      link: (props) => <Link {...props} to="/servers/$serverId/startup" params={params} />,
    },
    {
      key: "activity",
      label: t`Activity`,
      shown: can("server.activity.read"),
      link: (props) => <Link {...props} to="/servers/$serverId/activity" params={params} />,
    },
    {
      key: "webhooks",
      label: t`Webhooks`,
      shown: can("server.webhooks.read"),
      link: (props) => <Link {...props} to="/servers/$serverId/webhooks" params={params} />,
    },
    {
      key: "settings",
      label: t`Settings`,
      shown: showSettings,
      link: (props) => <Link {...props} to="/servers/$serverId/settings" params={params} />,
    },
  ];
  const shown = tabs.filter((tab) => tab.shown);
  const fold = shown.length > MAX_VISIBLE_TABS;
  const inline = fold ? shown.filter((tab) => !SECONDARY.has(tab.key)) : shown;
  const more = fold ? shown.filter((tab) => SECONDARY.has(tab.key)) : [];
  const activeMore = more.find((tab) => tab.key === openSection);
  const { listRef, more: edges } = useOverflowEdges(inline.length + more.length);
  return (
    <nav aria-label={t`Server sections`} className="mb-4 border-b md:mb-5">
      {/* TASK-0292 (MWG `tabs`, `scrollability-affordance-hints`): always one
          row; when it does not fit it scrolls sideways (the page never does)
          and fades out at the edge that has more tabs. */}
      <ul
        ref={listRef}
        data-more-start={edges.start || undefined}
        data-more-end={edges.end || undefined}
        className={cn(
          "-mb-px flex snap-x scroll-px-10 gap-x-4 sm:gap-x-5 overflow-x-auto overscroll-x-contain [scrollbar-width:thin]",
          edges.start && edges.end
            ? // physical: both ends fade, which has no direction.
              "[mask-image:linear-gradient(to_right,transparent,black_2.5rem,black_calc(100%-2.5rem),transparent)]"
            : edges.start
              ? "[mask-image:linear-gradient(to_right,transparent,black_2.5rem)] rtl:[mask-image:linear-gradient(to_left,transparent,black_2.5rem)]"
              : edges.end
                ? "[mask-image:linear-gradient(to_right,black_calc(100%-2.5rem),transparent)] rtl:[mask-image:linear-gradient(to_left,black_calc(100%-2.5rem),transparent)]"
                : undefined,
        )}
      >
        {inline.map((tab) => (
          <li key={tab.key}>{tab.link({ className: tabClass, children: tab.label })}</li>
        ))}
        {more.length > 0 && (
          <li>
            <DropdownMenu>
              {/* The menu button shows the open section's name, so the
                  current section is always visible in the row (AC-03). */}
              <DropdownMenuTrigger
                className={cn(tabClass, "gap-1")}
                data-status={activeMore !== undefined ? "active" : undefined}
                data-server-tabs-more=""
              >
                {activeMore !== undefined ? (
                  <>
                    {activeMore.label}
                    <span className="sr-only">
                      {" "}
                      <Trans>(more sections)</Trans>
                    </span>
                  </>
                ) : (
                  <Trans>More</Trans>
                )}
                <ChevronDownIcon aria-hidden="true" className="size-4" />
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="w-auto min-w-44">
                {more.map((tab) => (
                  <DropdownMenuLinkItem
                    key={tab.key}
                    render={tab.link(tab === activeMore ? { "aria-current": "page" } : {})}
                    className="justify-between gap-4"
                  >
                    {tab.label}
                    {tab === activeMore && <CheckIcon aria-hidden="true" />}
                  </DropdownMenuLinkItem>
                ))}
              </DropdownMenuContent>
            </DropdownMenu>
          </li>
        )}
      </ul>
    </nav>
  );
}

/** The width of the fade at an end that hides tabs (2.5 rem). */
const FADE = 40;

/**
 * Which ends of the tab row hide tabs (MWG `scrollability-affordance-hints`,
 * IntersectionObserver variant: the CSS-only fade needs registered properties
 * and keyframes in styles.css, which this page may not change). Also scrolls
 * the current tab into view when the page opens (every server page mounts its
 * own tab row), without moving the page.
 */
function useOverflowEdges(tabCount: number) {
  const listRef = useRef<HTMLUListElement>(null);
  const [more, setMore] = useState({ start: false, end: false });

  useEffect(() => {
    const list = listRef.current;
    if (list === null || typeof IntersectionObserver === "undefined") return;
    const first = list.firstElementChild;
    const last = list.lastElementChild;
    if (first === null || last === null) return;
    const observer = new IntersectionObserver(
      (entries) => {
        setMore((previous) => {
          let next = previous;
          for (const { target, intersectionRatio } of entries) {
            const hidden = intersectionRatio < 1;
            if (target === first && next.start !== hidden) next = { ...next, start: hidden };
            if (target === last && next.end !== hidden) next = { ...next, end: hidden };
          }
          return next;
        });
      },
      { root: list, threshold: 1, rootMargin: "1px" },
    );
    observer.observe(first);
    observer.observe(last);
    return () => observer.disconnect();
  });

  // The row changes after it mounts: the server's permissions remove tabs, the
  // web font widens the labels. The current tab is kept in view through that,
  // until the reader moves the row themselves.
  // biome-ignore lint/correctness/useExhaustiveDependencies: a different number of tabs means other elements to watch
  useEffect(() => {
    const list = listRef.current;
    if (list === null) return;
    const reveal = () => {
      const active = list.querySelector<HTMLElement>('[data-status="active"]');
      if (active === null || list.scrollWidth <= list.clientWidth) return;
      // Measured on the screen, so it holds in both writing directions.
      const row = list.getBoundingClientRect();
      const tab = active.getBoundingClientRect();
      // Clear of the fade at the edge, not only inside the box.
      if (tab.left < row.left + FADE || tab.right > row.right - FADE) {
        list.scrollLeft += (tab.left + tab.right - row.left - row.right) / 2;
      }
    };
    reveal();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(reveal);
    observer.observe(list);
    for (const tab of list.children) observer.observe(tab);
    const stop = () => observer.disconnect();
    const moves = ["pointerdown", "wheel", "keydown"] as const;
    for (const type of moves) list.addEventListener(type, stop, { passive: true });
    return () => {
      stop();
      for (const type of moves) list.removeEventListener(type, stop);
    };
  }, [tabCount]);

  return { listRef, more };
}
