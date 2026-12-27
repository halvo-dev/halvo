// The grouped main navigation (TASK-0253, Alpenglow B2). The everyday pages
// stay at the top; the admin pages sit in four collapsible groups (disclosure
// buttons with aria-expanded/aria-controls from Base UI's Collapsible);
// Settings and the account block stay at the foot. The same panel renders in
// the desktop sidebar and in the drawer.
import { Collapsible } from "@base-ui/react/collapsible";
import { useDirection } from "@base-ui/react/direction-provider";
import { Drawer } from "@base-ui/react/drawer";
import { useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link, useRouterState } from "@tanstack/react-router";
import {
  ActivityIcon,
  ArchiveIcon,
  ArrowRightLeftIcon,
  ArrowUpCircleIcon,
  ChevronRightIcon,
  DatabaseIcon,
  EggIcon,
  FileTextIcon,
  FolderSymlinkIcon,
  KeyRoundIcon,
  LayoutDashboardIcon,
  LogInIcon,
  type LucideIcon,
  NetworkIcon,
  PanelLeftIcon,
  ScrollTextIcon,
  ServerCogIcon,
  ServerIcon,
  SettingsIcon,
  ShieldIcon,
  TriangleAlertIcon,
  UsersIcon,
  WebhookIcon,
  XIcon,
} from "lucide-react";
import {
  Fragment,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useEffectEvent,
  useId,
  useRef,
  useState,
} from "react";
import { BrandMark } from "@/components/layout/brand-mark";
import {
  activeGroupOf,
  browserStorage,
  entryLabelOf,
  type GroupState,
  groupNavEntries,
  isGroupOpen,
  isPageElsewhere,
  type NavCandidate,
  type NavGroupId,
  type NavPath,
  type NavSection,
  pathMatches,
  readGroupState,
  writeGroupState,
} from "@/components/layout/nav-model";
import { PortalContainerContext } from "@/components/layout/portal-container";
import { buttonVariants } from "@/components/ui/button";
import { healthQueryOptions } from "@/features/admin-health/health-model";
import { HealthNavBadge } from "@/features/admin-health/health-page";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

export interface NavEntry {
  to: NavPath;
  label: string;
  icon: LucideIcon;
  exact?: boolean;
  badge?: ReactNode;
}

/**
 * The main navigation of the signed-in user. Permission filtering is
 * unchanged from the flat list: an entry shows when its check holds, and a
 * group without any permitted entry is not shown (hidden only, S-01).
 * `places` are all entries, for the header's page context: it does not depend
 * on the permissions, because the page itself says "no access".
 */
export function useMainNav(): { sections: NavSection<NavEntry>[]; places: NavEntry[] } {
  const { t } = useLingui();
  const user = useCurrentUser();
  const can = (key: Parameters<typeof canPerform>[1]) => canPerform(user, key);
  const candidates: NavCandidate<NavEntry>[] = [
    // Everyone: admins see their permitted widgets, others their own servers (D14, D31).
    {
      allowed: true,
      entry: { to: "/admin", label: t`Dashboard`, icon: LayoutDashboardIcon, exact: true },
    },
    { allowed: true, entry: { to: "/servers", label: t`Servers`, icon: ServerIcon } },
    // The backups and their targets have a key each: the entry opens the first
    // page of the area the caller may read.
    {
      allowed: can("admin.backups.read") || can("admin.backup_targets.read"),
      entry: {
        to:
          can("admin.backups.read") || !can("admin.backup_targets.read")
            ? "/admin/backups"
            : "/admin/backups/targets",
        label: t`Backups`,
        icon: ArchiveIcon,
      },
    },
    {
      allowed: can("admin.audit.read"),
      entry: { to: "/admin/activity", label: t`Audit log`, icon: ScrollTextIcon },
    },
    {
      group: "infrastructure",
      allowed: can("admin.nodes.read"),
      entry: { to: "/admin/nodes", label: t`Nodes`, icon: NetworkIcon },
    },
    {
      group: "infrastructure",
      allowed: can("admin.database_hosts.read"),
      entry: { to: "/admin/database-hosts", label: t`Databases`, icon: DatabaseIcon },
    },
    {
      group: "infrastructure",
      allowed: can("admin.mounts.read"),
      entry: { to: "/admin/mounts", label: t`Mounts`, icon: FolderSymlinkIcon },
    },
    // A section shows when the caller's grants (SPEC-0010 D53) hold its key on any node.
    {
      group: "management",
      allowed: can("admin.servers.read"),
      entry: { to: "/admin/servers", label: t`All servers`, icon: ServerCogIcon },
    },
    {
      group: "management",
      allowed: can("admin.users.read"),
      entry: { to: "/admin/users", label: t`Users`, icon: UsersIcon },
    },
    {
      group: "management",
      allowed: can("admin.roles.read"),
      entry: { to: "/admin/roles", label: t`Roles`, icon: ShieldIcon },
    },
    {
      group: "management",
      allowed: can("admin.eggs.read"),
      entry: { to: "/admin/eggs", label: t`Eggs`, icon: EggIcon },
    },
    // SPEC-0011 (TASK-0109): transfers between nodes.
    {
      group: "management",
      allowed: can("admin.servers.read"),
      entry: { to: "/admin/transfers", label: t`Transfers`, icon: ArrowRightLeftIcon },
    },
    {
      group: "access",
      allowed: can("admin.api_keys.read"),
      entry: { to: "/admin/api-keys", label: t`Application API keys`, icon: KeyRoundIcon },
    },
    {
      group: "access",
      allowed: can("admin.settings.read"),
      entry: { to: "/admin/identity-providers", label: t`Sign-in providers`, icon: LogInIcon },
    },
    {
      group: "access",
      allowed: can("admin.webhooks.read"),
      entry: { to: "/admin/webhooks", label: t`Webhooks`, icon: WebhookIcon },
    },
    {
      group: "system",
      allowed: can("admin.health.read"),
      entry: {
        to: "/admin/health",
        label: t`Health`,
        icon: ActivityIcon,
        badge: <HealthNavBadge enabled />,
      },
    },
    {
      group: "system",
      allowed: can("admin.logs.read"),
      entry: { to: "/admin/logs", label: t`Panel logs`, icon: FileTextIcon },
    },
    // SPEC-0012 (TASK-0118): panel and node updates.
    {
      group: "system",
      allowed: can("admin.updates.read"),
      entry: { to: "/admin/updates", label: t`Updates`, icon: ArrowUpCircleIcon },
    },
    {
      group: "foot",
      allowed: can("admin.settings.read"),
      entry: { to: "/admin/settings", label: t`Settings`, icon: SettingsIcon },
    },
  ];
  return {
    sections: groupNavEntries(candidates),
    places: candidates.map((candidate) => candidate.entry),
  };
}

/**
 * The area of the current page in the header: plain text, the page has its own
 * h1. Only this text follows the route. The shell itself must not: after a 401
 * the cache is cleared before the route leaves the shell, and a shell that
 * renders again on that change would load the session and account back into it.
 */
export function PageContext({
  places,
  className,
}: {
  places: NavEntry[];
  className?: string | undefined;
}) {
  const { t } = useLingui();
  const pathname = useRouterState({ select: (state) => state.location.pathname });
  const label = pathMatches(pathname, "/account") ? t`Account` : entryLabelOf(places, pathname);
  if (label === undefined) return null;
  return (
    <>
      <span aria-hidden="true" className="h-5 w-px shrink-0 bg-sidebar-border max-sm:hidden" />
      <p
        data-shell="context"
        // The page's own h1 has the full words; the bar stays on one line.
        title={label}
        className={cn(
          "min-w-0 truncate text-[0.9375rem] leading-tight font-semibold tracking-[-0.025em] sm:text-base min-[78.1875rem]:text-[1.0625rem]",
          className,
        )}
      >
        {label}
      </p>
    </>
  );
}

function useGroupLabel(): (id: NavGroupId) => string {
  const { t } = useLingui();
  return (id) => {
    switch (id) {
      case "infrastructure":
        return t({ message: "Infrastructure", context: "navigation group" });
      case "management":
        return t({ message: "Management", context: "navigation group" });
      case "access":
        return t({ message: "Access", context: "navigation group" });
      case "system":
        return t({ message: "System", context: "navigation group" });
    }
  };
}

/**
 * The open groups, stored per browser. The group of the current page opens
 * whenever the user navigates into it, so the active entry is never hidden
 * behind a closed heading; the user may still close it by hand afterwards
 * (a disclosure button that refuses to close would be a broken control).
 */
function useGroupState(activeGroup: NavGroupId | undefined) {
  const [state, setState] = useState<GroupState>(() => {
    const stored = readGroupState(browserStorage());
    return activeGroup === undefined ? stored : { ...stored, [activeGroup]: true };
  });
  useEffect(() => {
    if (activeGroup === undefined) return;
    setState((current) =>
      current[activeGroup] === true ? current : { ...current, [activeGroup]: true },
    );
  }, [activeGroup]);
  // Only a choice of the user is stored; opening the active group is derived.
  const setOpen = useCallback((id: NavGroupId, open: boolean) => {
    const storage = browserStorage();
    writeGroupState(storage, { ...readGroupState(storage), [id]: open });
    setState((current) => ({ ...current, [id]: open }));
  }, []);
  return [state, setOpen] as const;
}

/**
 * The look of an entry, shared with the bar of the top layout: quiet text, the
 * current page on a 12 % accent tint. 40 px high, 34 px in a low window, 44 px
 * on touch. The focus ring sits inside, because the panels clip overflow.
 * Forced colours drop the tint, so the current page takes the system's highlight.
 */
export const navItemClass =
  "flex min-h-10 items-center rounded-md text-sm font-medium text-sidebar-foreground transition-colors hover:bg-sidebar-accent hover:text-sidebar-accent-foreground focus-visible:-outline-offset-2 data-[status=active]:bg-primary/12 data-[status=active]:font-semibold data-[status=active]:text-primary forced-colors:data-[status=active]:forced-color-adjust-none forced-colors:data-[status=active]:bg-[Highlight] forced-colors:data-[status=active]:text-[HighlightText] motion-reduce:transition-none pointer-coarse:min-h-11 [@media(max-height:56.1875rem)_and_(pointer:fine)]:min-h-8.5";

/** Marks the entry on a page of its area that lies outside its path; the link itself knows only its path. */
export function useCurrentElsewhere(to: NavPath): {
  "data-status"?: "active";
  "aria-current"?: "page";
} {
  const elsewhere = useRouterState({
    select: (state) => isPageElsewhere(state.location.pathname, to),
  });
  return elsewhere ? { "data-status": "active", "aria-current": "page" } : {};
}

function NavLink({ entry, onNavigate }: { entry: NavEntry; onNavigate?: () => void }) {
  const Icon = entry.icon;
  const elsewhere = useCurrentElsewhere(entry.to);
  return (
    <Link
      to={entry.to}
      activeOptions={{ exact: entry.exact === true, includeSearch: false }}
      className={cn(navItemClass, "gap-2.5 py-1.5 pe-1 ps-3 leading-snug")}
      onClick={onNavigate}
      {...elsewhere}
    >
      <Icon aria-hidden="true" className="size-[1.0625rem] shrink-0" strokeWidth={1.75} />
      <span className="min-w-0 flex-1 hyphens-auto break-words">{entry.label}</span>
      {/* The space keeps the badge's sr-only text apart: "Health (1 check failed)". */}
      {entry.badge !== undefined && <> {entry.badge}</>}
    </Link>
  );
}

function NavList({
  entries,
  onNavigate,
  ...props
}: {
  entries: NavEntry[];
  onNavigate?: (() => void) | undefined;
  "aria-labelledby"?: string;
}) {
  return (
    <ul
      className="flex flex-col gap-[0.1875rem] [@media(max-height:56.1875rem)]:gap-0.5"
      {...props}
    >
      {entries.map((entry) => (
        <li key={entry.to}>
          <NavLink entry={entry} {...(onNavigate === undefined ? {} : { onNavigate })} />
        </li>
      ))}
    </ul>
  );
}

function NavGroup({
  id,
  entries,
  open,
  onOpenChange,
  onNavigate,
}: {
  id: NavGroupId;
  entries: NavEntry[];
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onNavigate?: (() => void) | undefined;
}) {
  const label = useGroupLabel();
  const headingId = useId();
  const badges = entries.filter((entry) => entry.badge !== undefined);
  return (
    <Collapsible.Root
      open={open}
      onOpenChange={onOpenChange}
      className="flex flex-col gap-1 data-open:mb-5 [@media(max-height:56.1875rem)]:data-open:mb-3"
    >
      <Collapsible.Trigger
        id={headingId}
        data-nav-group={id}
        className="group flex min-h-8 w-full cursor-pointer items-center gap-1.5 rounded-md py-1 pe-2 ps-3 text-start text-xs font-medium tracking-[0.07em] text-sidebar-foreground uppercase transition-colors hover:bg-sidebar-accent hover:text-sidebar-accent-foreground focus-visible:-outline-offset-2 motion-reduce:transition-none pointer-coarse:min-h-11"
      >
        <span className="min-w-0 hyphens-auto break-words">{label(id)}</span>
        {/* Closed: a failed health check stays visible, then how many pages the
            group holds (visual hint only; the list says it once open). The count
            sits in a fixed right-aligned column next to the chevron, so the
            counts of all groups line up; a badge renders straight into the row
            (no wrapper), so one that shows nothing takes no space. */}
        <span className="ms-auto flex shrink-0 items-center gap-1.5">
          {!open && badges.map((entry) => <Fragment key={entry.to}>{entry.badge}</Fragment>)}
          {!open && (
            <span
              aria-hidden="true"
              data-nav-group-count=""
              className="min-w-[2ch] text-end text-faint-foreground tabular-nums"
            >
              {entries.length}
            </span>
          )}
          <ChevronRightIcon
            aria-hidden="true"
            className="size-3.5 shrink-0 transition-transform ease-out group-data-panel-open:rotate-90 motion-reduce:transition-none"
          />
        </span>
      </Collapsible.Trigger>
      <Collapsible.Panel className="h-(--collapsible-panel-height) overflow-hidden transition-[height] duration-200 ease-out data-ending-style:h-0 data-starting-style:h-0 motion-reduce:transition-none">
        <NavList entries={entries} onNavigate={onNavigate} aria-labelledby={headingId} />
      </Collapsible.Panel>
    </Collapsible.Root>
  );
}

/** Room between the current entry and the edge of the list, so the fade does not cover it. */
const REVEAL_MARGIN = 28;

/**
 * Keeps the current entry fully in view of its scroll box, when a page opens
 * and when its group opens (`shown`); the list follows the group as it grows.
 * Only the sidebar's own boxes scroll, at once and without moving the focus.
 * As soon as the user does anything in the panel, it is theirs again.
 */
function useCurrentEntryInView(
  content: RefObject<HTMLElement | null>,
  pathname: string,
  shown: boolean,
) {
  // biome-ignore lint/correctness/useExhaustiveDependencies: a new page starts it again
  useEffect(() => {
    const inner = content.current;
    const list = inner?.closest<HTMLElement>("[data-nav-scroll]");
    const panel = inner?.closest<HTMLElement>("[data-nav-panel]");
    if (!shown || inner == null || list == null || panel == null) return;
    const reveal = () => {
      const entry = panel.querySelector("nav a[data-status=active]");
      if (entry === null || entry.getClientRects().length === 0) return;
      // In a very low window the whole panel scrolls instead of the list.
      for (const box of [list, panel]) {
        if (!box.contains(entry) || box.scrollHeight <= box.clientHeight) continue;
        const { top, bottom } = entry.getBoundingClientRect();
        const start = box.getBoundingClientRect().top + REVEAL_MARGIN;
        const end = start + box.clientHeight - 2 * REVEAL_MARGIN;
        if (top < start) box.scrollTop += top - start;
        else if (bottom > end) box.scrollTop += bottom - end;
      }
    };
    reveal();
    if (typeof ResizeObserver !== "function") return;
    const observer = new ResizeObserver(reveal);
    observer.observe(inner);
    observer.observe(list);
    const release = () => observer.disconnect();
    const byUser = ["wheel", "pointerdown", "keydown", "click"] as const;
    for (const type of byUser) panel.addEventListener(type, release, { passive: true });
    list.addEventListener("focusin", release);
    return () => {
      release();
      for (const type of byUser) panel.removeEventListener(type, release);
      list.removeEventListener("focusin", release);
    };
  }, [content, pathname, shown]);
}

/** The top entries and the groups; the foot is `NavPanel`'s. */
function GroupedNav({
  sections,
  topInBar,
  onNavigate,
}: {
  sections: NavSection<NavEntry>[];
  topInBar: boolean | undefined;
  onNavigate?: (() => void) | undefined;
}) {
  const pathname = useRouterState({ select: (state) => state.location.pathname });
  const activeGroup = activeGroupOf(sections, pathname);
  const [state, setOpen] = useGroupState(activeGroup);
  const content = useRef<HTMLDivElement>(null);
  useCurrentEntryInView(
    content,
    pathname,
    activeGroup === undefined || isGroupOpen(state, activeGroup),
  );
  return (
    // Folded headings sit close together; the top entries and an open group get room.
    // The width comes from the panel, not from the list: a classic scrollbar
    // (Windows, Linux) then stands in the side padding and takes no label room.
    <div ref={content} className="flex w-[calc(100cqw-1.75rem)] flex-col gap-1">
      {sections.map(({ id, entries }) => {
        if (id === "foot") return null;
        if (id === undefined) {
          return (
            <div
              key="top"
              className={cn("mb-5 [@media(max-height:56.1875rem)]:mb-3", topInBar && "md:hidden")}
            >
              <NavList entries={entries} onNavigate={onNavigate} />
            </div>
          );
        }
        return (
          <NavGroup
            key={id}
            id={id}
            entries={entries}
            open={isGroupOpen(state, id)}
            onOpenChange={(open) => setOpen(id, open)}
            onNavigate={onNavigate}
          />
        );
      })}
    </div>
  );
}

/** Whether `box` can still scroll up and down. */
function useScrollableEdges(box: RefObject<HTMLElement | null>): {
  above: boolean;
  below: boolean;
} {
  const [edges, setEdges] = useState({ above: false, below: false });
  useEffect(() => {
    const element = box.current;
    if (element === null) return;
    const update = () => {
      const above = element.scrollTop > 1;
      const below = element.scrollTop + element.clientHeight < element.scrollHeight - 1;
      setEdges((last) => (last.above === above && last.below === below ? last : { above, below }));
    };
    update();
    element.addEventListener("scroll", update, { passive: true });
    if (typeof ResizeObserver !== "function") {
      return () => element.removeEventListener("scroll", update);
    }
    // The window and the opening groups change the heights.
    const observer = new ResizeObserver(update);
    observer.observe(element);
    for (const child of element.children) observer.observe(child);
    return () => {
      element.removeEventListener("scroll", update);
      observer.disconnect();
    };
  }, [box]);
  return edges;
}

/**
 * The list goes on behind this edge. Forced colours have no gradients of the
 * page's own, and nothing may lie over the text there: a line stands instead.
 */
function ScrollFade({ edge, shown }: { edge: "top" | "bottom"; shown: boolean }) {
  return (
    <span
      aria-hidden="true"
      data-nav-fade={edge}
      data-shown={shown ? "" : undefined}
      className={cn(
        "pointer-events-none absolute inset-x-0 h-7 from-sidebar to-transparent opacity-0 transition-opacity duration-150 data-shown:opacity-100 motion-reduce:transition-none forced-colors:h-px forced-colors:bg-[CanvasText] forced-colors:bg-none",
        edge === "top" ? "top-0 bg-linear-to-b" : "bottom-0 bg-linear-to-t",
      )}
    />
  );
}

/**
 * The failed checks at the foot of the navigation while the list above does not
 * fit, so its mark on "Health" may be out of view: a failure is noticed without
 * scrolling. It does not follow the scroll position: coming and going, it would
 * change the list's height and cover the entry that has the focus. The health
 * page itself needs no way there: its own entry is current and kept in view.
 */
function FailedChecksLink({ onNavigate }: { onNavigate?: (() => void) | undefined }) {
  const { t, i18n } = useLingui();
  const failed = useQuery(healthQueryOptions).data?.failed_count ?? 0;
  const onHealthPage = useRouterState({
    select: (state) => state.location.pathname === "/admin/health",
  });
  if (failed === 0 || onHealthPage) return null;
  const count = new Intl.NumberFormat(i18n.locale).format(failed);
  return (
    <Link
      to="/admin/health"
      data-nav-failed-checks=""
      className={cn(navItemClass, "gap-2.5 py-1.5 pe-1 ps-3 leading-snug text-destructive")}
      onClick={onNavigate}
    >
      <TriangleAlertIcon
        aria-hidden="true"
        className="size-[1.0625rem] shrink-0"
        strokeWidth={1.75}
      />
      <span className="min-w-0 flex-1 hyphens-auto break-words">
        {failed === 1 ? t`1 check failed` : t`${count} checks failed`}
      </span>
    </Link>
  );
}

/**
 * The inside of the sidebar and of the drawer: the brand row, the navigation
 * and the account block. Only the list scrolls (`overscroll-contain` stops it
 * from chaining into the page; its entries take their width from the panel, so
 * a scrollbar neither shifts nor narrows them), so Settings and the account
 * stay visible. In a very low window (zoom, a phone held sideways)
 * the whole panel scrolls instead, or the list would shrink to nothing.
 */
function NavPanel({
  brand,
  sections,
  label,
  topInBar,
  account,
  onNavigate,
}: {
  brand: ReactNode;
  sections: NavSection<NavEntry>[];
  /** Names the navigation when the bar is the main one beside it. */
  label?: string | undefined;
  /** The everyday entries stand in the bar from 768 px on, so not here too. */
  topInBar?: boolean | undefined;
  account?: ReactNode;
  onNavigate?: () => void;
}) {
  const { t } = useLingui();
  const list = useRef<HTMLDivElement>(null);
  const more = useScrollableEdges(list);
  const failedChecks =
    (more.above || more.below) &&
    sections.some(({ entries }) => entries.some((entry) => entry.to === "/admin/health"));
  const foot = sections.find((section) => section.id === "foot");
  return (
    <div
      data-nav-panel=""
      className="flex h-full min-h-0 flex-col [@media(max-height:24rem)]:overflow-y-auto"
    >
      <div className="flex h-17 shrink-0 items-center justify-between gap-2 pe-2 ps-[1.4375rem]">
        {brand}
      </div>
      <nav
        aria-label={label ?? t`Main`}
        data-shell="sidebar"
        className="flex min-h-0 flex-1 flex-col [@media(max-height:24rem)]:flex-none"
      >
        <div className="@container relative flex min-h-0 flex-1 flex-col">
          <div
            ref={list}
            data-nav-scroll=""
            className="min-h-0 flex-1 scroll-py-7 overflow-y-auto overscroll-contain pt-4 pb-2 ps-3.5 [scrollbar-gutter:stable] [scrollbar-width:thin]"
          >
            <GroupedNav sections={sections} topInBar={topInBar} onNavigate={onNavigate} />
          </div>
          <ScrollFade edge="top" shown={more.above} />
          <ScrollFade edge="bottom" shown={more.below} />
        </div>
        {(foot !== undefined || failedChecks) && (
          <div className="flex shrink-0 flex-col gap-0.5 px-3.5 pt-2.5 pb-3.5">
            {failedChecks && <FailedChecksLink onNavigate={onNavigate} />}
            {foot !== undefined && <NavList entries={foot.entries} onNavigate={onNavigate} />}
          </div>
        )}
      </nav>
      {account !== undefined && (
        <div className="mx-3.5 shrink-0 border-t border-sidebar-border pt-3 pb-2.5">{account}</div>
      )}
    </div>
  );
}

/**
 * The desktop sidebar (wider than 1080 px): full height, in place while the
 * page scrolls. `100dvh` follows the visible viewport, so the foot stays
 * reachable when a tablet's browser bars show or hide. Its menus are portaled
 * into it, so they stay inside the landmark.
 */
export function Sidebar({
  sections,
  label,
  account,
}: {
  sections: NavSection<NavEntry>[];
  /** Names its navigation when the bar is the main one. */
  label?: string | undefined;
  account: ReactNode;
}) {
  const { t } = useLingui();
  const portal = useRef<HTMLDivElement>(null);
  return (
    <aside
      aria-label={t`Sidebar`}
      data-sidebar-control=""
      className="sticky top-0 z-35 hidden h-dvh w-[12.875rem] shrink-0 self-start border-e border-sidebar-border bg-sidebar min-[67.5625rem]:block min-[78.1875rem]:w-[14.625rem] min-[103.125rem]:w-[16.125rem]"
    >
      <PortalContainerContext value={portal}>
        <NavPanel brand={<BrandMark />} sections={sections} label={label} account={account} />
        <div ref={portal} className="contents" />
      </PortalContainerContext>
    </aside>
  );
}

/** Hides and shows the desktop sidebar; the drawer's button takes its place up to 1080 px. */
export function SidebarToggle({
  hidden,
  onHiddenChange,
}: {
  hidden: boolean;
  onHiddenChange: (hidden: boolean) => void;
}) {
  const { t } = useLingui();
  return (
    <button
      type="button"
      className={cn(
        buttonVariants({ variant: "ghost", size: "icon-lg" }),
        "hidden text-muted-foreground aria-expanded:bg-transparent min-[67.5625rem]:inline-flex",
      )}
      aria-label={t`Sidebar`}
      aria-expanded={!hidden}
      data-sidebar-control=""
      onClick={(event) => {
        // Safari and screen readers press it without focusing it; the focus
        // must not stay on a sidebar control that goes away.
        event.currentTarget.focus();
        onHiddenChange(!hidden);
      }}
    >
      <PanelLeftIcon aria-hidden="true" className="size-4.5" />
    </button>
  );
}

/** Calls `onChange` when the window crosses `query`. */
export function useMediaChange(query: string, onChange: () => void) {
  const handler = useEffectEvent(onChange);
  useEffect(() => {
    if (typeof window.matchMedia !== "function") return;
    const media = window.matchMedia(query);
    const change = () => handler();
    media.addEventListener("change", change);
    return () => media.removeEventListener("change", change);
  }, [query]);
}

/** The width that shows the sidebar and hides the drawer's button. */
export const SIDEBAR_QUERY = "(min-width: 67.5625rem)";

/** From this width on the layout shows its own navigation instead of the drawer. */
const DRAWER_UNTIL = {
  sidebar: { query: SIDEBAR_QUERY, trigger: "min-[67.5625rem]:hidden" },
  top: { query: "(min-width: 48rem)", trigger: "md:hidden" },
} as const;

/**
 * On small screens a button in the header opens the navigation as a drawer
 * from the left (Base UI Drawer: modal, focus trapped inside, Esc, swipe to
 * close, focus back to the button). Following a link closes it; so does
 * growing the window until the layout shows its own navigation again. The other
 * way round (a smaller window, zoom) its button takes over the focus of a
 * sidebar control that the same step hides, or the focus would fall to the page.
 */
export function NavDrawer({
  sections,
  layout,
  topInBar,
  account,
}: {
  sections: NavSection<NavEntry>[];
  layout: keyof typeof DRAWER_UNTIL;
  /** The everyday entries stand in the bar from 768 px on, so not here too. */
  topInBar?: boolean | undefined;
  /** The account block; `close` closes the drawer. */
  account?: (close: () => void) => ReactNode;
}) {
  const { t } = useLingui();
  const [open, setOpen] = useState(false);
  const pathname = useRouterState({ select: (state) => state.location.pathname });
  // Any navigation closes it, also one from outside the list (the brand link);
  // adjusted during render, so the drawer never paints open on the new page.
  const [shownPath, setShownPath] = useState(pathname);
  if (shownPath !== pathname) {
    setShownPath(pathname);
    setOpen(false);
  }
  const { query: wide, trigger } = DRAWER_UNTIL[layout];
  useEffect(() => {
    if (!open || typeof window.matchMedia !== "function") return;
    const query = window.matchMedia(wide);
    const close = () => {
      if (query.matches) setOpen(false);
    };
    close();
    query.addEventListener("change", close);
    return () => query.removeEventListener("change", close);
  }, [open, wide]);
  const direction = useDirection();
  const button = useRef<HTMLButtonElement>(null);
  // Chromium drops the focus of a hidden control before the media query's event,
  // WebKit and Firefox after it, so both are watched. A control that lost the
  // focus this way is no longer rendered; the button is, or `focus` does nothing.
  const takeOver = useCallback((from: EventTarget | null) => {
    if (
      from instanceof Element &&
      from.closest("[data-sidebar-control]") !== null &&
      from.getClientRects().length === 0
    ) {
      button.current?.focus();
    }
  }, []);
  useMediaChange(wide, () => takeOver(document.activeElement));
  useEffect(() => {
    const lost = (event: FocusEvent) => {
      if (event.relatedTarget === null) takeOver(event.target);
    };
    document.addEventListener("focusout", lost);
    return () => document.removeEventListener("focusout", lost);
  }, [takeOver]);
  return (
    <Drawer.Root
      open={open}
      onOpenChange={setOpen}
      swipeDirection={direction === "rtl" ? "right" : "left"}
    >
      <Drawer.Trigger
        ref={button}
        className={cn(
          buttonVariants({ variant: "ghost", size: "icon-lg" }),
          "text-muted-foreground",
          trigger,
        )}
        aria-label={t`Open navigation`}
      >
        <PanelLeftIcon aria-hidden="true" className="size-4.5" />
      </Drawer.Trigger>
      <Drawer.Portal>
        <Drawer.Backdrop className="fixed inset-0 z-50 min-h-dvh bg-black/75 opacity-[calc(1-var(--drawer-swipe-progress,0))] transition-opacity duration-300 ease-out data-ending-style:opacity-0 data-starting-style:opacity-0 data-swiping:duration-0 motion-reduce:transition-none" />
        <Drawer.Viewport className="fixed inset-0 z-50 flex items-stretch justify-start">
          <Drawer.Popup className="h-full w-59 max-w-[calc(100vw-3rem)] translate-x-(--drawer-swipe-movement-x) border-e border-sidebar-border bg-sidebar text-sidebar-foreground shadow-lg outline-none transition-transform duration-300 ease-[cubic-bezier(0.32,0.72,0,1)] data-ending-style:-translate-x-full data-starting-style:-translate-x-full rtl:data-ending-style:translate-x-full rtl:data-starting-style:translate-x-full data-swiping:select-none data-swiping:duration-0 motion-reduce:transition-none">
            {/* The account menu goes to the body, not to the shell's header: that one is
                inert behind the modal drawer. */}
            <PortalContainerContext value={undefined}>
              <Drawer.Title className="sr-only">{t`Navigation`}</Drawer.Title>
              <NavPanel
                brand={
                  <>
                    <BrandMark />
                    <Drawer.Close
                      className={cn(
                        buttonVariants({ variant: "ghost", size: "icon-lg" }),
                        "text-muted-foreground",
                      )}
                      aria-label={t`Close navigation`}
                    >
                      <XIcon aria-hidden="true" />
                    </Drawer.Close>
                  </>
                }
                sections={sections}
                topInBar={topInBar}
                account={account?.(() => setOpen(false))}
                onNavigate={() => setOpen(false)}
              />
            </PortalContainerContext>
          </Drawer.Popup>
        </Drawer.Viewport>
      </Drawer.Portal>
    </Drawer.Root>
  );
}
