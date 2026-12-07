import { Menu as MenuPrimitive } from "@base-ui/react/menu";
import { Trans, useLingui } from "@lingui/react/macro";
import { Link, useMatchRoute } from "@tanstack/react-router";
import { ChevronDownIcon, CircleAlertIcon } from "lucide-react";
import { Fragment, type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";
import { PaletteTrigger } from "@/components/command-palette/palette-trigger";
import { BrandMark } from "@/components/layout/brand-mark";
import {
  MobileNavDrawer,
  type NavEntry,
  SidebarNav,
  useNavSections,
} from "@/components/layout/main-nav";
import { PortalContainerContext } from "@/components/layout/portal-container";
import { ThemeToggle } from "@/components/layout/theme-toggle";
import { LanguageSaveNotice, UserMenu } from "@/components/layout/user-menu";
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
  useAccountChangeSync,
  useAccountRegion,
  useNavigationLayout,
} from "@/features/account/applied-preferences";
import { useSignOut } from "@/features/auth/use-sign-out";
import { BannerList } from "@/features/notifications/banner-list";
import { NotificationCenter } from "@/features/notifications/notification-center";
import { UpdateBanner } from "@/features/updates/update-banner";
import { cn } from "@/lib/utils";

// Nachtrelief (TASK-0262): the current page is a raised plate with a hairline
// and its icon in the alpenglow, as in the sidebar.
const navLinkClass =
  "flex min-h-10 items-center gap-2 rounded-md px-3 py-2 text-sm font-medium text-sidebar-foreground transition-colors hover:bg-accent hover:text-sidebar-accent-foreground data-[status=active]:bg-sidebar-accent data-[status=active]:text-sidebar-accent-foreground data-[status=active]:shadow-[inset_0_0_0_1px_var(--border-strong)] [&[data-status=active]>svg]:text-primary";
/** A top-bar entry stays on one line; what does not fit moves into "More". */
const topLinkClass = `${navLinkClass} whitespace-nowrap`;
const menuLinkClass =
  "flex min-h-10 cursor-default items-center gap-2 rounded-md px-2 py-1.5 text-sm outline-hidden select-none focus:bg-accent focus:text-accent-foreground data-highlighted:bg-accent data-highlighted:text-accent-foreground data-[status=active]:font-semibold";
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
  return (
    <Link to={entry.to} activeOptions={{ exact: entry.exact === true }} className={className}>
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
 * The navigation layout `top` (SPEC-0009 D25): one row under the header with
 * the same entries; the ones that do not fit are in the "More" menu (Base UI
 * menu: arrow keys, Home/End, typeahead, Esc). Below `md` it is the same
 * wrapped list as the sidebar layout on a phone.
 */
function TopNav({ entries }: { entries: NavEntry[] }) {
  const { t } = useLingui();
  const matchRoute = useMatchRoute();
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
  const overflowActive = overflow.some(
    (entry) => matchRoute({ to: entry.to, fuzzy: entry.exact !== true }) !== false,
  );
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
    <nav aria-label={t`Main`} className="hidden border-b border-sidebar-border p-2 md:block">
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
                  render={<Link to={entry.to} activeOptions={{ exact: entry.exact === true }} />}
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

/**
 * The signed-in frame (TASK-0253): the header (and, in the top-bar layout,
 * the bar) sticks to the top; the sidebar sticks below it and scrolls on its
 * own; only the page content moves with the document scroll. The document
 * keeps scrolling (not an inner container), so find-in-page, scroll
 * restoration, anchor jumps and the mobile browser bars behave as usual.
 */
export function AppShell({ children }: { children: ReactNode }) {
  const signOut = useSignOut();
  const portalContainer = useRef<HTMLDivElement>(null);
  const shellRef = useRef<HTMLDivElement>(null);
  const topRef = useRef<HTMLDivElement>(null);
  const layout = useNavigationLayout();
  useAccountChangeSync();
  useAccountRegion();
  useStickyTop(shellRef, topRef);
  const sections = useNavSections();
  const entries = sections.flatMap((section) => section.entries);
  return (
    <PortalContainerContext value={portalContainer}>
      <div
        ref={shellRef}
        className="flex min-h-svh flex-col [--shell-top:3.5rem]"
        data-navigation={layout}
      >
        <a
          href="#main"
          className="sr-only z-50 rounded-md bg-primary px-3 py-2 text-sm font-semibold text-primary-foreground focus:not-sr-only focus:fixed focus:top-2 focus:left-3"
        >
          <Trans>Skip to main content</Trans>
        </a>
        {/* A translucent bar over the dusk (mockup C); the blur keeps text that
            scrolls beneath it from competing with the header. */}
        <div
          ref={topRef}
          className="sticky top-0 z-40 bg-background/92 backdrop-blur-[10px]"
          data-shell="top"
        >
          <header className="flex h-14 items-center justify-between gap-2 border-b pr-4 pl-3.5">
            <div className="flex min-w-0 items-center gap-1">
              <MobileNavDrawer sections={sections} />
              <BrandMark />
            </div>
            <div className="flex items-center gap-1">
              {/* TASK-0443: the Wegweiser palette (Ctrl/⌘ K). */}
              <PaletteTrigger pages={entries} />
              <NotificationCenter />
              <ThemeToggle />
              <UserMenu onSignOut={() => void signOut.signOut()} />
              {/* Menus are portaled here, inside the banner landmark; `contents` keeps it out of the layout. */}
              <div ref={portalContainer} className="contents" />
            </div>
          </header>
          {layout === "top" && <TopNav entries={entries} />}
        </div>
        <div className="flex flex-1">
          {layout === "sidebar" && <SidebarNav sections={sections} />}
          <main
            id="main"
            tabIndex={-1}
            className="min-w-0 flex-1 px-4 pt-5 pb-12 outline-none md:px-8 md:pt-7 md:pb-14"
          >
            {signOut.failed && (
              <Alert variant="destructive" className="mb-6">
                <CircleAlertIcon aria-hidden="true" />
                <AlertTitle>
                  <Trans>Sign-out failed</Trans>
                </AlertTitle>
                <AlertDescription className="flex flex-col items-start gap-3">
                  <p>
                    <Trans>You are still signed in. Check your connection and try again.</Trans>
                  </p>
                  <Button
                    variant="outline"
                    aria-busy={signOut.pending}
                    disabled={signOut.pending}
                    onClick={() => void signOut.signOut()}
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
          </main>
        </div>
      </div>
    </PortalContainerContext>
  );
}
