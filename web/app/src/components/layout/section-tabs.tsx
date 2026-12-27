// TASK-0320: the one tab row of pages that share tabs by route (account,
// admin settings, backups, database hosts). Before, the account and settings
// rows used underlined tabs and the backup and database rows pill tabs that
// wrapped into a second row on phones. Alpenglow `.tabs` (quiet labels on one
// hairline, the current one in the accent with an underline), as in `AdminTabs`.
// MWG `tabs` (strategy 1): one row that scrolls sideways when it does not fit,
// and the current tab is scrolled into view of the row, not the page. The
// router marks the current link with `aria-current="page"`; a caller that
// decides it itself (the settings areas behind hash links) passes its own.
import { type ReactNode, useEffect, useRef } from "react";
import { directionOf } from "@/lib/i18n";

export const sectionTabClass =
  "relative inline-flex min-h-10 flex-none touch-manipulation items-center whitespace-nowrap rounded-md px-1 pt-2 pb-3 text-sm font-medium text-muted-foreground transition-colors hover:text-foreground focus-visible:outline-offset-[-2px] motion-reduce:transition-none pointer-coarse:min-h-11 aria-[current=page]:text-primary aria-[current=page]:after:absolute aria-[current=page]:after:inset-x-0.5 aria-[current=page]:after:bottom-0 aria-[current=page]:after:h-0.5 aria-[current=page]:after:bg-primary forced-colors:aria-[current=page]:after:bg-[Highlight]";

/** Scrolls the tab row (not the page) so `tab` is in view: the current one, or the focused one. */
export function keepTabInView(
  list: HTMLElement | null,
  tab: HTMLElement | null | undefined = list?.querySelector<HTMLElement>("[aria-current=page]"),
) {
  if (tab == null || list == null) return;
  const row = list.getBoundingClientRect();
  const box = tab.getBoundingClientRect();
  if (box.left >= row.left && box.right <= row.right) return;
  // 16 px before the tab stay in view; right-to-left rows start at the right.
  list.scrollLeft +=
    directionOf(document.documentElement.lang) === "rtl"
      ? box.right - row.right + 16
      : box.left - row.left - 16;
}

/**
 * The tab row: a labelled `nav` with one `li` per tab. Children are `li`
 * elements holding a router `Link` with `sectionTabClass`. Render it through
 * `PageHeader`'s `tabs`, so the row sits right under the title on every tab.
 */
export function SectionTabs({ label, children }: { label: string; children: ReactNode }) {
  const list = useRef<HTMLUListElement>(null);
  // After every render: the current tab changes with the route.
  useEffect(() => {
    keepTabInView(list.current);
  });
  return (
    <nav aria-label={label} className="min-w-0" data-section-tabs="">
      <ul
        ref={list}
        onFocus={(event) => keepTabInView(event.currentTarget, event.target)}
        className="flex min-w-0 gap-x-4 overflow-x-auto overscroll-x-contain border-b [scrollbar-width:thin]"
      >
        {children}
      </ul>
    </nav>
  );
}
