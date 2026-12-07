// TASK-0253: the grouped main navigation. Dashboard and Servers stay at the
// top; the admin pages sit in four collapsible groups (disclosure buttons
// with aria-expanded/aria-controls from Base UI's Collapsible). The same list
// renders in the desktop sidebar and in the mobile drawer.
import { Collapsible } from "@base-ui/react/collapsible";
import { Drawer } from "@base-ui/react/drawer";
import { useLingui } from "@lingui/react/macro";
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
  MenuIcon,
  NetworkIcon,
  ScrollTextIcon,
  ServerCogIcon,
  ServerIcon,
  SettingsIcon,
  ShieldIcon,
  UsersIcon,
  WebhookIcon,
  XIcon,
} from "lucide-react";
import { Fragment, type ReactNode, useCallback, useEffect, useId, useState } from "react";
import { BrandMark } from "@/components/layout/brand-mark";
import {
  activeGroupOf,
  browserStorage,
  type GroupState,
  groupNavEntries,
  isGroupOpen,
  type NavCandidate,
  type NavGroupId,
  type NavPath,
  type NavSection,
  readGroupState,
  writeGroupState,
} from "@/components/layout/nav-model";
import { buttonVariants } from "@/components/ui/button";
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
 * The main navigation of the signed-in user, grouped. Permission filtering
 * is unchanged from the flat list: an entry shows when its check holds, and
 * a group without any permitted entry is not shown (hidden only, S-01).
 */
export function useNavSections(): NavSection<NavEntry>[] {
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
    // A section shows when the caller's grants (SPEC-0010 D53) hold its key on any node.
    {
      group: "servers",
      allowed: can("admin.servers.read"),
      entry: { to: "/admin/servers", label: t`All servers`, icon: ServerCogIcon },
    },
    {
      group: "servers",
      allowed: can("admin.eggs.read"),
      entry: { to: "/admin/eggs", label: t`Eggs`, icon: EggIcon },
    },
    // SPEC-0011 (TASK-0109): transfers between nodes.
    {
      group: "servers",
      allowed: can("admin.servers.read"),
      entry: { to: "/admin/transfers", label: t`Transfers`, icon: ArrowRightLeftIcon },
    },
    {
      group: "servers",
      allowed: can("admin.backups.read") || can("admin.backup_targets.manage"),
      entry: { to: "/admin/backups", label: t`Backups`, icon: ArchiveIcon },
    },
    {
      group: "infrastructure",
      allowed: can("admin.nodes.manage"),
      entry: { to: "/admin/nodes", label: t`Nodes`, icon: NetworkIcon },
    },
    {
      group: "infrastructure",
      allowed: can("admin.mounts.read"),
      entry: { to: "/admin/mounts", label: t`Mounts`, icon: FolderSymlinkIcon },
    },
    {
      group: "infrastructure",
      allowed: can("admin.database_hosts.manage"),
      entry: { to: "/admin/database-hosts", label: t`Databases`, icon: DatabaseIcon },
    },
    {
      group: "access",
      allowed: can("admin.users.read"),
      entry: { to: "/admin/users", label: t`Users`, icon: UsersIcon },
    },
    {
      group: "access",
      allowed: can("admin.roles.read"),
      entry: { to: "/admin/roles", label: t`Roles`, icon: ShieldIcon },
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
      allowed: can("admin.audit.read"),
      entry: { to: "/admin/activity", label: t`Audit log`, icon: ScrollTextIcon },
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
      group: "system",
      allowed: can("admin.settings.read"),
      entry: { to: "/admin/settings", label: t`Settings`, icon: SettingsIcon },
    },
  ];
  return groupNavEntries(candidates);
}

function useGroupLabel(): (id: NavGroupId) => string {
  const { t } = useLingui();
  return (id) => {
    switch (id) {
      case "servers":
        return t({ message: "Servers & games", context: "navigation group" });
      case "infrastructure":
        return t({ message: "Infrastructure", context: "navigation group" });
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

// The focus ring sits inside the entry: the collapsible panels clip overflow.
// Nachtrelief (TASK-0262): the current page is a raised plate with a hairline
// and its icon in the alpenglow; the others are quiet terrain text.
const itemClass =
  "flex min-h-9 focus-visible:-outline-offset-2 items-center gap-2.5 rounded-md px-2.5 py-1.5 text-sm leading-snug text-sidebar-foreground transition-colors hover:bg-accent hover:text-sidebar-accent-foreground data-[status=active]:bg-sidebar-accent data-[status=active]:text-sidebar-accent-foreground data-[status=active]:shadow-[inset_0_0_0_1px_var(--border-strong)] motion-reduce:transition-none [&[data-status=active]>svg]:text-primary";

function NavLink({ entry, onNavigate }: { entry: NavEntry; onNavigate?: () => void }) {
  const Icon = entry.icon;
  return (
    <Link
      to={entry.to}
      activeOptions={{ exact: entry.exact === true }}
      className={itemClass}
      onClick={onNavigate}
    >
      <Icon
        aria-hidden="true"
        className="size-4 shrink-0 text-muted-foreground"
        strokeWidth={1.75}
      />
      <span className="min-w-0 flex-1 break-words">{entry.label}</span>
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
    <ul className="flex flex-col gap-0.5" {...props}>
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
  active,
  onOpenChange,
  onNavigate,
}: {
  id: NavGroupId;
  entries: NavEntry[];
  open: boolean;
  active: boolean;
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
      className="flex flex-col gap-0.5 data-open:mb-3"
    >
      <Collapsible.Trigger
        id={headingId}
        data-nav-group={id}
        data-active={active ? "" : undefined}
        className="group flex min-h-8 w-full focus-visible:-outline-offset-2 cursor-pointer items-center gap-1.5 rounded-md px-2.5 py-1 text-left text-xs font-semibold tracking-[0.02em] text-sidebar-foreground transition-colors hover:bg-accent hover:text-sidebar-accent-foreground data-active:text-sidebar-accent-foreground motion-reduce:transition-none"
      >
        <span className="min-w-0 break-words">{label(id)}</span>
        {/* Closed: a failed health check stays visible, then how many pages the
            group holds (visual hint only; the list says it once open). The count
            sits in a fixed right-aligned column next to the chevron, so the
            counts of all groups line up; a badge renders straight into the row
            (no wrapper), so one that shows nothing takes no space. */}
        <span className="ml-auto flex shrink-0 items-center gap-1.5">
          {!open && badges.map((entry) => <Fragment key={entry.to}>{entry.badge}</Fragment>)}
          {!open && (
            <span
              aria-hidden="true"
              data-nav-group-count=""
              className="min-w-[2ch] text-right font-medium text-faint-foreground tabular-nums"
            >
              {entries.length}
            </span>
          )}
          <ChevronRightIcon
            aria-hidden="true"
            className="size-3.5 shrink-0 text-muted-foreground transition-transform ease-out group-data-panel-open:rotate-90 motion-reduce:transition-none"
          />
        </span>
      </Collapsible.Trigger>
      <Collapsible.Panel className="h-(--collapsible-panel-height) overflow-hidden transition-[height] duration-200 ease-out data-ending-style:h-0 data-starting-style:h-0 motion-reduce:transition-none">
        <NavList entries={entries} onNavigate={onNavigate} aria-labelledby={headingId} />
      </Collapsible.Panel>
    </Collapsible.Root>
  );
}

/** The grouped list, for the sidebar and the drawer. */
export function GroupedNav({
  sections,
  onNavigate,
}: {
  sections: NavSection<NavEntry>[];
  onNavigate?: () => void;
}) {
  const pathname = useRouterState({ select: (state) => state.location.pathname });
  const activeGroup = activeGroupOf(sections, pathname);
  const [state, setOpen] = useGroupState(activeGroup);
  return (
    // Closed headings sit close together; the top entries and an open group get room.
    <div className="flex flex-col gap-1">
      {sections.map((section) =>
        section.id === undefined ? (
          <div key="top" className="mb-3">
            <NavList entries={section.entries} onNavigate={onNavigate} />
          </div>
        ) : (
          <NavGroup
            key={section.id}
            id={section.id}
            entries={section.entries}
            open={isGroupOpen(state, section.id)}
            active={activeGroup === section.id}
            onOpenChange={(open) => setOpen(section.id as NavGroupId, open)}
            onNavigate={onNavigate}
          />
        ),
      )}
    </div>
  );
}

/**
 * The desktop sidebar (from `md`): it stays in place below the header and
 * scrolls on its own. `100dvh` follows the visible viewport, so the last
 * entries stay reachable when a tablet's browser bars show or hide; the
 * stable gutter keeps the entries from shifting when a group opens and the
 * scrollbar appears; `overscroll-contain` stops its scroll from chaining
 * into the page.
 */
export function SidebarNav({ sections }: { sections: NavSection<NavEntry>[] }) {
  const { t } = useLingui();
  return (
    <nav
      aria-label={t`Main`}
      data-shell="sidebar"
      className="sticky top-(--shell-top) hidden h-[calc(100dvh-var(--shell-top))] w-60 shrink-0 self-start lg:w-64 overflow-y-auto overscroll-contain border-r border-sidebar-border py-3 pr-1.5 pl-2.5 [scrollbar-gutter:stable] [scrollbar-width:thin] md:block"
    >
      <GroupedNav sections={sections} />
    </nav>
  );
}

const DESKTOP_QUERY = "(min-width: 48rem)";

/**
 * Below `md`: a menu button in the header opens the navigation as a drawer
 * from the left (Base UI Drawer: modal, focus trapped inside, Esc, swipe to
 * close, focus back to the button). Following a link closes it; so does
 * growing the window to the desktop layout, where the sidebar takes over.
 */
export function MobileNavDrawer({ sections }: { sections: NavSection<NavEntry>[] }) {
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
  useEffect(() => {
    if (!open || typeof window.matchMedia !== "function") return;
    const query = window.matchMedia(DESKTOP_QUERY);
    const close = () => {
      if (query.matches) setOpen(false);
    };
    close();
    query.addEventListener("change", close);
    return () => query.removeEventListener("change", close);
  }, [open]);
  return (
    <Drawer.Root open={open} onOpenChange={setOpen} swipeDirection="left">
      <Drawer.Trigger
        className={cn(buttonVariants({ variant: "ghost", size: "icon-lg" }), "-ml-2 md:hidden")}
        aria-label={t`Open navigation`}
      >
        <MenuIcon aria-hidden="true" />
      </Drawer.Trigger>
      <Drawer.Portal>
        <Drawer.Backdrop className="fixed inset-0 z-50 min-h-dvh bg-black/55 opacity-[calc(1-var(--drawer-swipe-progress,0))] transition-opacity duration-300 ease-out data-ending-style:opacity-0 data-starting-style:opacity-0 data-swiping:duration-0 motion-reduce:transition-none" />
        <Drawer.Viewport className="fixed inset-0 z-50 flex items-stretch justify-start">
          <Drawer.Popup className="flex h-full w-72 max-w-[calc(100vw-3rem)] translate-x-(--drawer-swipe-movement-x) flex-col border-r border-sidebar-border bg-sidebar text-sidebar-foreground shadow-lg outline-none transition-transform duration-300 ease-[cubic-bezier(0.32,0.72,0,1)] data-ending-style:-translate-x-full data-starting-style:-translate-x-full data-swiping:select-none data-swiping:duration-0 motion-reduce:transition-none">
            <div className="flex h-14 shrink-0 items-center justify-between gap-2 border-b border-sidebar-border pr-2 pl-4">
              <Drawer.Title className="sr-only">{t`Navigation`}</Drawer.Title>
              <BrandMark />
              <Drawer.Close
                className={buttonVariants({ variant: "ghost", size: "icon-lg" })}
                aria-label={t`Close navigation`}
              >
                <XIcon aria-hidden="true" />
              </Drawer.Close>
            </div>
            <nav
              aria-label={t`Main`}
              className="min-h-0 flex-1 overflow-y-auto overscroll-contain px-3 py-4"
            >
              <GroupedNav sections={sections} onNavigate={() => setOpen(false)} />
            </nav>
          </Drawer.Popup>
        </Drawer.Viewport>
      </Drawer.Portal>
    </Drawer.Root>
  );
}
