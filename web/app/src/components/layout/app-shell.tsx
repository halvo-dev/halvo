import { Menu as MenuPrimitive } from "@base-ui/react/menu";
import { Trans, useLingui } from "@lingui/react/macro";
import { Link, useRouterState } from "@tanstack/react-router";
import { ChevronDownIcon, CircleAlertIcon } from "lucide-react";
import {
  Fragment,
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { PaletteTrigger } from "@/components/command-palette/palette-trigger";
import { BrandMark } from "@/components/layout/brand-mark";
import { ButtonLabels } from "@/components/layout/button-labels";
import {
  NavDrawer,
  type NavEntry,
  navItemClass,
  PageContext,
  Sidebar,
  SidebarToggle,
  useCurrentElsewhere,
  useMainNav,
} from "@/components/layout/main-nav";
import {
  belongsTo,
  browserStorage,
  readSidebarHidden,
  splitNavigation,
  writeSidebarHidden,
} from "@/components/layout/nav-model";
import { PortalContainerContext } from "@/components/layout/portal-container";
import { ThemeToggle } from "@/components/layout/theme-toggle";
import { AccountBlock, LanguageSaveNotice, UserMenu } from "@/components/layout/user-menu";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { LazyUploadTray } from "@/components/upload-tray/lazy-upload-tray";
import { UploadGuard } from "@/components/upload-tray/upload-guard";
import {
  type ContentWidth,
  useAccountChangeSync,
  useAccountRegion,
  useShellPreferences,
} from "@/features/account/applied-preferences";
import { useSignOut } from "@/features/auth/use-sign-out";
import { BannerList } from "@/features/notifications/banner-list";
import { NotificationCenter } from "@/features/notifications/notification-center";
import { UpdateBanner } from "@/features/updates/update-banner";
import { installNodeOriginWatch } from "@/lib/node-trust";
import { cn } from "@/lib/utils";

/** A top-bar entry stays on one line; what does not fit moves into "More". */
const topLinkClass = `${navItemClass} gap-2 px-3 py-2 whitespace-nowrap`;
const menuLinkClass =
  "flex min-h-10 cursor-default items-center gap-2 rounded-md px-2 py-1.5 text-sm outline-hidden select-none focus:bg-accent focus:text-accent-foreground data-highlighted:bg-accent data-highlighted:text-accent-foreground data-[status=active]:font-semibold";
/**
 * `content_width`: the most the page takes of the main column. 94 % of it are
 * always the page, level with the header's padding, so a small screen looks the
 * same with every choice (density rule 3 is the default).
 */
const CONTENT_WIDTH_CLASS: Readonly<Record<ContentWidth, string>> = {
  default: "max-w-[100rem]",
  narrow: "max-w-[64rem]",
  wide: "max-w-[120rem]",
  full: "",
};
/** `gap-1` between top-bar entries, in CSS px. */
const TOP_BAR_GAP = 4;

function EntryContent({ entry }: { entry: NavEntry }) {
  const Icon = entry.icon;
  return (
    <>
      <Icon aria-hidden="true" className="size-4 shrink-0" />
      {entry.label}
      {entry.badge !== undefined && <> {entry.badge}</>}
    </>
  );
}

function NavItem({ entry, className }: { entry: NavEntry; className: string }) {
  const elsewhere = useCurrentElsewhere(entry.to);
  return (
    <Link
      to={entry.to}
      activeOptions={{ exact: entry.exact === true, includeSearch: false }}
      className={className}
      {...elsewhere}
    >
      <EntryContent entry={entry} />
    </Link>
  );
}

/**
 * The number of top-bar entries that fit into `available` CSS px: all of them
 * if they fit, otherwise as many as fit next to the "More" button, in order.
 * A bar without a width is not laid out (hidden below `md`), so nothing moves.
 */
export function visibleEntryCount(
  widths: readonly number[],
  available: number,
  moreWidth: number,
  gap: number,
): number {
  if (available <= 0) return widths.length;
  const total = widths.reduce((sum, width, index) => sum + width + (index > 0 ? gap : 0), 0);
  if (total <= available) return widths.length;
  let used = moreWidth;
  let count = 0;
  for (const width of widths) {
    if (used + gap + width > available) break;
    used += gap + width;
    count += 1;
  }
  return count;
}

/**
 * The bar of the navigation layouts `top` (SPEC-0009 D25) and `mixed`
 * (TASK-0600): one row under the header with its entries; the ones that do not fit are in the "More" menu (Base UI
 * menu: arrow keys, Home/End, typeahead, Esc). Below `md` it is the same
 * wrapped list as the sidebar layout on a phone.
 */
function TopNav({ entries }: { entries: NavEntry[] }) {
  const { t } = useLingui();
  const barRef = useRef<HTMLDivElement>(null);
  const measureRef = useRef<HTMLUListElement>(null);
  const moreMeasureRef = useRef<HTMLSpanElement>(null);
  const [visible, setVisible] = useState(entries.length);

  useLayoutEffect(() => {
    const bar = barRef.current;
    const measure = measureRef.current;
    const more = moreMeasureRef.current;
    if (bar === null || measure === null || more === null) return;
    // Fractional widths: rounded up for what has to fit, down for the room it has.
    const width = (element: Element) => Math.ceil(element.getBoundingClientRect().width);
    const update = () => {
      const widths = Array.from(measure.children, width);
      setVisible(
        visibleEntryCount(
          widths,
          Math.floor(bar.getBoundingClientRect().width),
          width(more),
          TOP_BAR_GAP,
        ),
      );
    };
    update();
    if (typeof ResizeObserver !== "function") return;
    // The bar follows the window; the hidden copy follows the labels (a language switch).
    const observer = new ResizeObserver(update);
    observer.observe(bar);
    observer.observe(measure);
    observer.observe(more);
    return () => observer.disconnect();
  }, []);

  const shown = entries.slice(0, visible);
  const overflow = entries.slice(visible);
  const overflowActive = useRouterState({
    select: (state) => overflow.some((entry) => belongsTo(state.location.pathname, entry)),
  });
  const moreContent = (badges: NavEntry[]) => (
    <>
      <Trans>More</Trans>
      {/* A badge of a hidden entry (a failed health check) stays visible on the trigger;
          its own sr-only text makes the name "More (1 check failed)". */}
      {badges.map((entry) => (
        <Fragment key={entry.to}> {entry.badge}</Fragment>
      ))}
      <ChevronDownIcon aria-hidden="true" className="size-4 shrink-0" />
    </>
  );
  const withBadge = (list: NavEntry[]) => list.filter((entry) => entry.badge !== undefined);

  return (
    // Below `md` the drawer from the header's menu button takes over (TASK-0253).
    <nav
      aria-label={t`Main`}
      className="hidden border-b border-sidebar-border px-[calc(3%-0.75rem)] py-1.5 md:block"
    >
      <div ref={barRef} className="relative flex min-w-0 items-center gap-1">
        <ul className="flex min-w-0 items-center gap-1">
          {shown.map((entry) => (
            <li key={entry.to}>
              <NavItem entry={entry} className={topLinkClass} />
            </li>
          ))}
        </ul>
        {overflow.length > 0 && (
          <DropdownMenu>
            <DropdownMenuTrigger
              className={cn(topLinkClass, "cursor-pointer")}
              data-status={overflowActive ? "active" : undefined}
            >
              {moreContent(withBadge(overflow))}
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-auto min-w-56">
              {overflow.map((entry) => (
                <MenuPrimitive.LinkItem
                  key={entry.to}
                  closeOnClick
                  label={entry.label}
                  className={menuLinkClass}
                  render={
                    <Link
                      to={entry.to}
                      activeOptions={{ exact: entry.exact === true, includeSearch: false }}
                    />
                  }
                >
                  <EntryContent entry={entry} />
                </MenuPrimitive.LinkItem>
              ))}
            </DropdownMenuContent>
          </DropdownMenu>
        )}
        {/* An invisible copy of every entry and of "More", only to measure what fits.
            "More" is measured with every badge any entry may move into it, so its
            width does not depend on what is hidden (no measuring loop). */}
        <div
          aria-hidden="true"
          inert
          className="pointer-events-none invisible absolute size-0 overflow-hidden"
        >
          <ul ref={measureRef} className="flex w-max gap-1">
            {entries.map((entry) => (
              <li key={entry.to} className={topLinkClass}>
                <EntryContent entry={entry} />
              </li>
            ))}
          </ul>
          <span ref={moreMeasureRef} className={cn(topLinkClass, "w-max")}>
            {moreContent(withBadge(entries))}
          </span>
        </div>
      </div>
    </nav>
  );
}

/**
 * Keeps `--shell-top` (on `shell`) and the page's `scroll-padding-top` at the
 * height of the sticky top block, so the sidebar starts right below it and a
 * focused element scrolled into view is never hidden behind the header
 * (WCAG 2.4.11). The top block can grow: the top-bar layout adds a row.
 */
function useStickyTop(
  shell: RefObject<HTMLDivElement | null>,
  top: RefObject<HTMLDivElement | null>,
): void {
  useLayoutEffect(() => {
    const shellElement = shell.current;
    const topElement = top.current;
    if (shellElement === null || topElement === null) return;
    const root = document.documentElement;
    const update = () => {
      const height = `${Math.ceil(topElement.getBoundingClientRect().height)}px`;
      shellElement.style.setProperty("--shell-top", height);
      root.style.scrollPaddingTop = height;
    };
    update();
    const observer = typeof ResizeObserver === "function" ? new ResizeObserver(update) : undefined;
    observer?.observe(topElement);
    return () => {
      observer?.disconnect();
      root.style.removeProperty("scroll-padding-top");
    };
  }, [shell, top]);
}

function PageButtonLabels({ shell }: { shell: RefObject<HTMLElement | null> }) {
  const path = useRouterState({ select: (state) => state.location.pathname });
  return <ButtonLabels key={path} shell={shell} />;
}

/**
 * The signed-in frame (Alpenglow B2): the sidebar has the full height, the
 * header belongs to the main column. In the top layout the header spans the
 * page, carries the brand and the account menu, and the bar sits below it. The
 * mixed layout is both: the sidebar with the admin groups, and in the main
 * column the header with the bar of the everyday pages.
 * Only the page content moves with the document scroll. The document keeps
 * scrolling (not an inner container), so find-in-page, scroll restoration,
 * anchor jumps and the mobile browser bars behave as usual.
 */
export function AppShell({ children }: { children: ReactNode }) {
  const { t } = useLingui();
  const signOut = useSignOut();
  const portalContainer = useRef<HTMLDivElement>(null);
  const shellRef = useRef<HTMLDivElement>(null);
  const topRef = useRef<HTMLDivElement>(null);
  const { navigation, contentWidth, buttonStyle } = useShellPreferences();
  const [sidebarHidden, setSidebarHidden] = useState(() => readSidebarHidden(browserStorage()));
  useAccountChangeSync();
  useAccountRegion();
  useStickyTop(shellRef, topRef);
  // TASK-0704: only the pages of the shell connect to nodes; the sign-in page does not load this.
  useEffect(() => installNodeOriginWatch(), []);
  const { sections, places } = useMainNav();
  const entries = sections.flatMap((section) => section.entries);
  const { layout, bar, side } = splitNavigation(sections, navigation);
  const inSidebar = layout !== "top";
  const mixed = layout === "mixed";
  const leave = () => void signOut.signOut();
  return (
    <PortalContainerContext value={portalContainer}>
      <div
        ref={shellRef}
        className="flex min-h-svh [--shell-top:4.25rem]"
        data-navigation={layout}
        data-content-width={contentWidth}
        data-button-style={buttonStyle}
      >
        <a
          href="#main"
          className="sr-only z-50 rounded-md bg-primary px-3 py-2 text-sm font-semibold text-primary-foreground focus:not-sr-only focus:fixed focus:top-2 focus:start-3"
        >
          <Trans>Skip to main content</Trans>
        </a>
        {inSidebar && !sidebarHidden && (
          <Sidebar
            sections={side}
            label={mixed ? t`Admin area` : undefined}
            account={<AccountBlock onSignOut={leave} />}
          />
        )}
        <div className="flex min-w-0 flex-1 flex-col">
          <div ref={topRef} className="sticky top-0 z-40 bg-sidebar" data-shell="top">
            <header className="flex min-h-15 items-center gap-2 border-b border-sidebar-border px-[3%] sm:gap-3.5 min-[67.5625rem]:min-h-17">
              <NavDrawer
                sections={sections}
                layout={inSidebar ? "sidebar" : "top"}
                topInBar={mixed}
                {...(inSidebar && {
                  account: (close: () => void) => (
                    // A failed sign-out or language save is reported in the page
                    // behind the drawer, so both close it.
                    <AccountBlock
                      onLanguageSwitch={close}
                      onSignOut={() => {
                        close();
                        leave();
                      }}
                    />
                  ),
                })}
              />
              {inSidebar ? (
                <SidebarToggle
                  hidden={sidebarHidden}
                  onHiddenChange={(hidden) => {
                    writeSidebarHidden(browserStorage(), hidden);
                    setSidebarHidden(hidden);
                  }}
                />
              ) : (
                <div className="max-md:hidden">
                  <BrandMark />
                </div>
              )}
              {/* The top layout has one button more: no room for the text on a phone. */}
              <PageContext places={places} className={inSidebar ? undefined : "max-sm:hidden"} />
              <div className="ms-auto flex shrink-0 items-center gap-1 sm:gap-2.5">
                {/* TASK-0443: the Wegweiser palette (Ctrl/⌘ K). */}
                <PaletteTrigger pages={entries} />
                <NotificationCenter />
                <ThemeToggle />
                {!inSidebar && <UserMenu onSignOut={leave} />}
              </div>
              {/* Menus are portaled here, inside the banner landmark. Out of the
                  flow, not `contents`: an open menu would become a flex item and
                  its gap would push the controls to the left. */}
              <div ref={portalContainer} className="absolute" />
            </header>
            {bar.length > 0 && <TopNav entries={bar} />}
          </div>
          <main id="main" tabIndex={-1} className="min-w-0 flex-1 outline-none">
            <div
              className={cn(
                "mx-auto w-[94%] pt-4.5 pb-15 md:pt-6.5",
                CONTENT_WIDTH_CLASS[contentWidth],
              )}
              data-shell="content"
            >
              {/* It stays while the next try runs: its button holds the focus. */}
              {signOut.failures > 0 && (
                <Alert variant="destructive" className="mb-6">
                  <CircleAlertIcon aria-hidden="true" />
                  <AlertTitle>
                    <Trans>Sign-out failed</Trans>
                  </AlertTitle>
                  <AlertDescription className="flex flex-col items-start gap-3">
                    <p key={signOut.failures}>
                      <Trans>You are still signed in. Check your connection and try again.</Trans>
                    </p>
                    <Button
                      variant="outline"
                      aria-busy={signOut.pending}
                      aria-disabled={signOut.pending}
                      onClick={leave}
                    >
                      <Trans>Try signing out again</Trans>
                    </Button>
                  </AlertDescription>
                </Alert>
              )}
              <LanguageSaveNotice />
              <BannerList />
              <UpdateBanner />
              <UploadGuard />
              <LazyUploadTray />
              {children}
            </div>
          </main>
        </div>
        <PageButtonLabels shell={shellRef} />
      </div>
    </PortalContainerContext>
  );
}
