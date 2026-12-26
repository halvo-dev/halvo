// TASK-0304 (density rules 1 and 5): long admin detail pages split into tabs
// whose selection lives in the URL (`?tab=`), so every tab can be linked.
// MWG `tabs`: an ARIA tablist of buttons, selection by activation (selecting
// changes the URL), arrow keys move focus, the selected tab is marked by
// `aria-selected` with an underline (not colour alone), one row that scrolls
// when it does not fit. A panel mounts on its first visit and then stays
// mounted, so unsaved edits survive a tab switch; inactive panels are
// `hidden="until-found"`, which keeps visited ones in the browser's
// find-in-page, and `beforematch` selects the tab of a match.
import {
  type KeyboardEvent,
  type ReactNode,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

export interface AdminTab<K extends string> {
  id: K;
  label: string;
  /** Unsaved changes inside the tab: the label says so. */
  dirtyLabel?: string | undefined;
}

/** Reads a `?tab=` value: one of `ids`, or undefined for the first tab. */
export function parseTab<K extends string>(ids: readonly K[], value: unknown): K | undefined {
  return ids.find((id) => id === value);
}

/** The tab of `SectionTabs` (components/layout/section-tabs.tsx), keyed on `aria-selected`. */
const tabClass =
  "relative inline-flex min-h-10 flex-none touch-manipulation items-center rounded-md px-1 pt-2 pb-3 text-sm font-medium whitespace-nowrap text-muted-foreground transition-colors hover:text-foreground focus-visible:outline-offset-[-2px] motion-reduce:transition-none pointer-coarse:min-h-11 aria-selected:text-primary aria-selected:after:absolute aria-selected:after:inset-x-0.5 aria-selected:after:bottom-0 aria-selected:after:h-0.5 aria-selected:after:bg-primary forced-colors:aria-selected:after:bg-[Highlight]";

export function AdminTabs<K extends string>({
  label,
  tabs,
  active,
  onSelect,
  notice,
  children,
}: {
  /** The accessible name of the tablist. */
  label: string;
  tabs: readonly AdminTab<K>[];
  active: K;
  onSelect: (id: K) => void;
  /** What concerns every tab (warnings), once, between the tabs and the panel. */
  notice?: ReactNode;
  children: (id: K) => ReactNode;
}) {
  const base = useId();
  const listRef = useRef<HTMLDivElement>(null);
  const selected = tabs.some((tab) => tab.id === active) ? active : tabs[0]?.id;

  // Keep the selected tab in view of the scrolling tablist (not the page).
  useEffect(() => {
    const tab = listRef.current?.querySelector<HTMLElement>(`[data-tab="${selected}"]`);
    const list = listRef.current;
    if (tab === null || tab === undefined || list === null) return;
    const left = tab.offsetLeft - list.offsetLeft;
    if (left < list.scrollLeft || left + tab.offsetWidth > list.scrollLeft + list.clientWidth) {
      list.scrollLeft = Math.max(0, left - 16);
    }
  }, [selected]);

  function onKeyDown(event: KeyboardEvent<HTMLDivElement>) {
    const buttons = [...(listRef.current?.querySelectorAll<HTMLButtonElement>("[role=tab]") ?? [])];
    const index = buttons.indexOf(document.activeElement as HTMLButtonElement);
    if (index === -1) return;
    let next: number | undefined;
    if (event.key === "ArrowRight") next = (index + 1) % buttons.length;
    else if (event.key === "ArrowLeft") next = (index - 1 + buttons.length) % buttons.length;
    else if (event.key === "Home") next = 0;
    else if (event.key === "End") next = buttons.length - 1;
    if (next === undefined) return;
    event.preventDefault();
    buttons[next]?.focus();
  }

  return (
    <div className="flex min-w-0 flex-col" data-admin-tabs="">
      <div
        ref={listRef}
        role="tablist"
        aria-label={label}
        onKeyDown={onKeyDown}
        className="flex min-w-0 gap-x-4 overflow-x-auto overscroll-x-contain border-b [scrollbar-width:thin]"
      >
        {tabs.map((tab) => (
          <button
            key={tab.id}
            type="button"
            role="tab"
            id={`${base}-tab-${tab.id}`}
            aria-selected={tab.id === selected}
            tabIndex={tab.id === selected ? 0 : -1}
            className={tabClass}
            data-tab={tab.id}
            onClick={() => {
              if (tab.id !== selected) onSelect(tab.id);
            }}
          >
            {tab.label}
            {tab.dirtyLabel !== undefined && (
              <span
                className="ml-1.5 inline-block size-1.5 rounded-full bg-warning"
                aria-hidden="true"
              />
            )}
            {/* The space sits outside the hidden text so the name reads "Overview (unsaved)". */}
            {tab.dirtyLabel !== undefined && " "}
            {tab.dirtyLabel !== undefined && <span className="sr-only">{tab.dirtyLabel}</span>}
          </button>
        ))}
      </div>
      {notice}
      {tabs.map((tab) => (
        <TabPanel
          key={tab.id}
          id={`${base}-panel-${tab.id}`}
          labelledBy={`${base}-tab-${tab.id}`}
          active={tab.id === selected}
          onMatch={() => onSelect(tab.id)}
          tab={tab.id}
        >
          {children(tab.id)}
        </TabPanel>
      ))}
    </div>
  );
}

function TabPanel({
  id,
  labelledBy,
  active,
  onMatch,
  tab,
  children,
}: {
  id: string;
  labelledBy: string;
  active: boolean;
  onMatch: () => void;
  tab: string;
  children: ReactNode;
}) {
  const ref = useRef<HTMLDivElement>(null);
  const match = useRef(onMatch);
  useEffect(() => {
    match.current = onMatch;
  });
  // A panel mounts its content when its tab is first opened and keeps it
  // afterwards: the page loads only the first tab's data, and unsaved edits
  // survive switching tabs.
  const [seen, setSeen] = useState(active);
  if (active && !seen) setSeen(true);
  // React has no `hidden="until-found"`; set it before paint. Browsers without
  // support treat it as plain `hidden` (MWG: an enhancement, no polyfill).
  useLayoutEffect(() => {
    const panel = ref.current;
    if (panel === null) return;
    if (active) panel.removeAttribute("hidden");
    else panel.setAttribute("hidden", "until-found");
  }, [active]);
  useEffect(() => {
    const panel = ref.current;
    if (panel === null) return;
    const listener = () => match.current();
    panel.addEventListener("beforematch", listener);
    return () => panel.removeEventListener("beforematch", listener);
  }, []);
  return (
    <div ref={ref} id={id} role="tabpanel" aria-labelledby={labelledBy} data-tab-panel={tab}>
      {/* Spacing lives on a child: an until-found panel keeps its own box. */}
      {seen && <div className="flex min-w-0 flex-col gap-5 pt-5">{children}</div>}
    </div>
  );
}
