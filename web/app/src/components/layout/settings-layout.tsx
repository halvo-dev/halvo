// The settings shell (TASK-0288, page audit P-11): one layout for the admin
// settings and the account tabs. A sticky section nav on the left with
// scrollspy (MWG `scrollspy`: `scroll-target-group` + `:target-current` where
// supported, IntersectionObserver elsewhere, `aria-current` mirrored for
// assistive technology), each setting as a row (label and description left and
// control right in a wide panel, stacked in a narrow one) and one sticky save bar that
// appears on change instead of a save button per section.
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { ChevronDownIcon, CircleAlertIcon, CircleCheckIcon } from "lucide-react";
import {
  Children,
  type ComponentProps,
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { Button } from "@/components/ui/button";
import { regionFocusClass } from "@/lib/focus";
import { cn } from "@/lib/utils";

/**
 * A nav link moves focus to its section (MWG `scrollspy`); keyboard users see
 * where they landed with the focus ring around the section.
 */
const targetFocusClass = regionFocusClass;

export interface SettingsNavSection {
  /** The DOM ID of the section (the fragment of its link). */
  id: string;
  title: string;
}

const navLinkClass =
  "relative flex min-h-10 items-center rounded-md px-3 py-2 text-sm break-words text-muted-foreground transition-colors hover:bg-accent hover:text-foreground focus-visible:outline-offset-[-2px] aria-[current=true]:bg-primary/12 aria-[current=true]:font-semibold aria-[current=true]:text-foreground";

function supportsTargetGroup(): boolean {
  return typeof CSS !== "undefined" && CSS.supports("scroll-target-group: auto");
}

/**
 * The section in view. Browsers with `scroll-target-group` track it natively
 * (`:target-current`); we read their answer when scrolling ends. Elsewhere an
 * IntersectionObserver on a band in the upper third of the viewport decides.
 * `aria-current` carries the state for assistive technology and for the look,
 * so one link is marked at a time. A chosen link stays current until the
 * user scrolls again: a section near the end of the page cannot scroll up to
 * the band, and would otherwise lose to its neighbour.
 */
function useScrollSpy(
  ids: readonly string[],
  nav: RefObject<HTMLElement | null>,
): [string, (id: string) => void] {
  const [active, setActive] = useState(ids[0] ?? "");
  const chosen = useRef(false);
  const key = ids.join(" ");
  useEffect(() => {
    const list = key === "" ? [] : key.split(" ");
    if (list.length === 0) return;
    const release = (event: Event) => {
      if (event instanceof KeyboardEvent && (event.key === "Enter" || event.key === " ")) return;
      chosen.current = false;
    };
    const userScroll = ["wheel", "touchstart", "keydown"] as const;
    for (const type of userScroll) window.addEventListener(type, release, { passive: true });
    const stop = () => {
      for (const type of userScroll) window.removeEventListener(type, release);
    };
    if (supportsTargetGroup()) {
      const sync = () => {
        if (chosen.current) return;
        const current = nav.current?.querySelector<HTMLAnchorElement>("a:target-current");
        const id = current?.hash.slice(1);
        if (id !== undefined && id !== "") setActive(id);
      };
      sync();
      document.addEventListener("scrollend", sync);
      return () => {
        stop();
        document.removeEventListener("scrollend", sync);
      };
    }
    if (typeof IntersectionObserver !== "function") return stop;
    const visible = new Set<string>();
    const observer = new IntersectionObserver(
      (entries) => {
        for (const entry of entries) {
          if (entry.isIntersecting) visible.add(entry.target.id);
          else visible.delete(entry.target.id);
        }
        if (chosen.current) return;
        const first = list.find((id) => visible.has(id));
        if (first !== undefined) setActive(first);
      },
      { rootMargin: "-20% 0px -60% 0px", threshold: 0 },
    );
    for (const id of list) {
      const element = document.getElementById(id);
      if (element !== null) observer.observe(element);
    }
    return () => {
      stop();
      observer.disconnect();
    };
  }, [key, nav]);
  const choose = (id: string) => {
    chosen.current = true;
    setActive(id);
  };
  return [active, choose];
}

function SectionLinks({
  sections,
  active,
  onNavigate,
}: {
  sections: readonly SettingsNavSection[];
  active: string;
  onNavigate: (id: string) => void;
}) {
  return (
    <ul className="flex flex-col gap-0.5 [scroll-target-group:auto]">
      {sections.map((section) => (
        <li key={section.id}>
          <a
            href={`#${section.id}`}
            className={navLinkClass}
            aria-current={section.id === active ? "true" : undefined}
            onClick={() => onNavigate(section.id)}
          >
            {section.title}
          </a>
        </li>
      ))}
    </ul>
  );
}

/**
 * The page body of a settings page: the section nav (sticky at the left from
 * 1024 px, a disclosure above the content below that) and the sections.
 */
export function SettingsLayout({
  sections,
  label,
  children,
  aside,
}: {
  sections: readonly SettingsNavSection[];
  /** The accessible name of the section nav. */
  label: string;
  children: ReactNode;
  /** Shown under the nav at 1024 px and wider (a short fact or a hint). */
  aside?: ReactNode;
}) {
  const desktopNav = useRef<HTMLElement>(null);
  const [active, choose] = useScrollSpy(
    sections.map((section) => section.id),
    desktopNav,
  );
  const [open, setOpen] = useState(false);
  const activeTitle = sections.find((section) => section.id === active)?.title;
  return (
    <div
      className="grid min-w-0 gap-6 lg:grid-cols-[minmax(11rem,13rem)_minmax(0,1fr)] lg:gap-10"
      data-settings-layout
    >
      {sections.length > 1 && (
        <>
          <nav
            ref={desktopNav}
            aria-label={label}
            className="hidden self-start lg:sticky lg:top-[calc(var(--shell-top,4.25rem)+1.5rem)] lg:flex lg:flex-col lg:gap-6"
          >
            <SectionLinks sections={sections} active={active} onNavigate={choose} />
            {aside}
          </nav>
          {/* Phones and tablets: the same links behind one disclosure, so the
              fields start on the first screen (audit §3.6: no link cloud). */}
          <details
            className="group min-w-0 rounded-xl border bg-card lg:hidden"
            open={open}
            onToggle={(event) => setOpen(event.currentTarget.open)}
          >
            <summary className="flex min-h-11 cursor-pointer list-none items-center justify-between gap-3 rounded-xl px-4 py-2 text-sm font-medium focus-visible:outline-offset-[-2px] [&::-webkit-details-marker]:hidden">
              <span className="min-w-0 break-words">
                <Trans>On this page</Trans>
                {activeTitle !== undefined && (
                  <span className="font-normal text-muted-foreground"> · {activeTitle}</span>
                )}
              </span>
              <ChevronDownIcon
                aria-hidden="true"
                className="size-4 shrink-0 text-muted-foreground transition-transform group-open:rotate-180 motion-reduce:transition-none"
              />
            </summary>
            <nav aria-label={label} className="border-t px-1.5 py-1.5">
              <SectionLinks
                sections={sections}
                active={active}
                onNavigate={(id) => {
                  choose(id);
                  setOpen(false);
                }}
              />
            </nav>
          </details>
        </>
      )}
      <div className={cn("flex min-w-0 flex-col gap-6", sections.length <= 1 && "lg:col-span-2")}>
        {children}
      </div>
    </div>
  );
}

/**
 * One section of a settings page: a heading, a short description and a
 * framed list of rows. `id` is the target of its nav link; `tabIndex=-1`
 * lets the link move focus here (MWG `scrollspy`).
 */
export function SettingsSection({
  id,
  title,
  description,
  action,
  children,
  framed: framedProp,
  className,
}: {
  id: string;
  title: string;
  description?: ReactNode;
  action?: ReactNode;
  children: ReactNode;
  /** False for content that brings its own frame (a table, an alert). */
  framed?: boolean;
  className?: string;
}) {
  const framed = framedProp ?? true;
  const headingId = `${id}-title`;
  return (
    <section
      id={id}
      tabIndex={-1}
      aria-labelledby={headingId}
      className={cn("flex min-w-0 scroll-mt-6 flex-col gap-3", targetFocusClass, className)}
      data-settings-section={id}
    >
      <div className="flex flex-wrap items-end justify-between gap-x-6 gap-y-3">
        <div className="flex max-w-[72ch] min-w-0 flex-col gap-1">
          <h2 id={headingId} className="text-section break-words">
            {title}
          </h2>
          {description !== undefined && description !== null && (
            <div className="text-sm text-pretty break-words text-muted-foreground">
              {description}
            </div>
          )}
        </div>
        {action !== undefined && <div className="max-w-full shrink-0">{action}</div>}
      </div>
      {framed ? <SettingsPanel>{children}</SettingsPanel> : children}
    </section>
  );
}

/** The frame of a section's rows: one panel with hairlines between rows. */
export function SettingsPanel({ className, ...props }: ComponentProps<"div">) {
  return (
    <div
      className={cn(
        "@container/settings flex min-w-0 flex-col divide-y rounded-xl border bg-card",
        className,
      )}
      {...props}
    />
  );
}

/** The head of a panel whose rows reach its edges. */
export function PanelHead({ id, children }: { id: string; children: ReactNode }) {
  return (
    <h2
      id={id}
      className="flex items-center gap-2 px-4 py-3.5 text-section sm:px-[1.4375rem] sm:pt-5"
    >
      {children}
    </h2>
  );
}

const rowClass =
  "grid min-w-0 gap-x-8 gap-y-2 px-4 py-3.5 transition-shadow duration-200 data-dirty:shadow-[inset_2px_0_0_var(--primary)] rtl:data-dirty:shadow-[inset_-2px_0_0_var(--primary)] sm:px-[1.4375rem] @2xl/settings:grid-cols-[minmax(0,5fr)_minmax(0,6fr)] motion-reduce:transition-none";
const rowDescriptionClass =
  "flex min-w-0 flex-col gap-1.5 text-sm break-words text-muted-foreground";

function hasContent(node: ReactNode): boolean {
  return node !== undefined && node !== null && node !== false;
}

/**
 * One setting: what it is (label, description, lock tags) on the left, the
 * control and its messages on the right; stacked while its panel is narrower
 * than 42 rem (a container query, so the half-width columns of the mail page
 * stack too): below that, badges and help text would break every few words.
 *
 * A switch goes into `toggle` (`SettingsToggle`): it is small enough to stay
 * beside its label in a narrow panel too, at the right edge, with the
 * description and `children` (messages, reset) below both.
 */
export function SettingsRow({
  label,
  description,
  toggle,
  children,
  className,
  ...props
}: {
  label: ReactNode;
  description?: ReactNode;
  toggle?: ReactNode;
  children?: ReactNode;
} & Omit<ComponentProps<"div">, "children">) {
  if (toggle !== undefined) {
    // No messages, no second line: `false` and `null` children do not count.
    const messages = Children.toArray(children).length > 0;
    return (
      <div
        className={cn(
          rowClass,
          "grid-cols-[minmax(0,1fr)_auto]",
          messages && "@2xl/settings:grid-rows-[auto_1fr]",
          className,
        )}
        {...props}
      >
        {/* Narrow: label and description are items of the grid themselves, so
            the description runs below the switch over the full width. */}
        <div
          className={cn(
            "contents @2xl/settings:flex @2xl/settings:min-w-0 @2xl/settings:flex-col @2xl/settings:gap-1.5",
            messages && "@2xl/settings:row-span-2",
          )}
        >
          <div className="min-w-0 self-center @2xl/settings:self-auto">{label}</div>
          {hasContent(description) && (
            <div className={cn(rowDescriptionClass, "order-last col-span-full")}>{description}</div>
          )}
        </div>
        <div className="min-w-0 self-center @2xl/settings:self-start">{toggle}</div>
        {messages && (
          <div className="order-last col-span-full flex min-w-0 flex-col gap-2 @2xl/settings:col-span-1 @2xl/settings:col-start-2">
            {children}
          </div>
        )}
      </div>
    );
  }
  return (
    <div className={cn(rowClass, className)} {...props}>
      <div className="flex min-w-0 flex-col gap-1.5">
        {label}
        {hasContent(description) && <div className={rowDescriptionClass}>{description}</div>}
      </div>
      {children !== undefined && <div className="flex min-w-0 flex-col gap-2">{children}</div>}
    </div>
  );
}

/**
 * A checkbox drawn as a switch (MWG `switch`): a native checkbox with the
 * HTML `switch` attribute, so keyboard, form and label behaviour stay native
 * and Safari 17.4+ exposes it as a switch itself. Chromium and Firefox lack
 * the attribute and the polyfill would be a new dependency, so the fallback is
 * the polyfill's own result: `role="switch"` and a track and thumb drawn
 * here with `appearance: none` (every engine, so the look is the same).
 */
export function SettingsSwitch({
  className,
  checked,
  ...props
}: Omit<ComponentProps<"input">, "type" | "checked"> & { checked: boolean }) {
  return (
    <input
      type="checkbox"
      switch=""
      role="switch"
      checked={checked}
      aria-checked={checked}
      className={cn(
        "relative h-6 w-10 shrink-0 cursor-pointer appearance-none rounded-full border border-input bg-track bg-[radial-gradient(circle_at_center,var(--muted-foreground)_0_6px,transparent_7px)] bg-size-[22px_22px] bg-position-[left_0px_center] rtl:bg-position-[right_0px_center] bg-no-repeat transition-[background-color,background-position,border-color] duration-200 ease-[cubic-bezier(0.16,1,0.3,1)] outline-none checked:border-primary checked:bg-primary checked:bg-[radial-gradient(circle_at_center,var(--primary-foreground)_0_6px,transparent_7px)] checked:bg-position-[right_0px_center] rtl:checked:bg-position-[left_0px_center] focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring aria-disabled:cursor-not-allowed aria-disabled:opacity-60 disabled:cursor-not-allowed disabled:opacity-60 aria-invalid:border-destructive motion-reduce:transition-none forced-colors:appearance-auto",
        className,
      )}
      {...props}
    />
  );
}

/**
 * The switch of a `SettingsRow` with its state as a word. In a narrow panel
 * the word stands before the switch, so the switches line up at the right edge.
 */
export function SettingsToggle({ checked, ...props }: ComponentProps<typeof SettingsSwitch>) {
  return (
    <div className="flex min-h-6 flex-row-reverse items-center gap-3 @2xl/settings:min-h-10 @2xl/settings:flex-row">
      <SettingsSwitch checked={checked} {...props} />
      <span aria-hidden="true" className="text-sm text-muted-foreground">
        {checked ? <Trans>On</Trans> : <Trans>Off</Trans>}
      </span>
    </div>
  );
}

export type SaveBarStatus =
  | { kind: "idle" }
  | { kind: "saved"; text: string }
  | { kind: "failed"; text: string };

/**
 * The one save action of a settings page: sticky at the bottom while there
 * are unsaved changes ("3 Änderungen · Verwerfen · Speichern"). The status
 * line stays in the accessibility tree so a result is announced after the
 * bar hides. While the bar shows, the page's `scroll-padding-bottom` keeps a
 * focused field from hiding behind it (WCAG 2.4.11).
 */
export function SettingsSaveBar({
  changes,
  pending,
  status,
  onSave,
  onDiscard,
  saveLabel,
}: {
  changes: number;
  pending: boolean;
  status: SaveBarStatus;
  onSave: () => void;
  onDiscard: () => void;
  saveLabel?: string;
}) {
  const { t } = useLingui();
  const bar = useRef<HTMLElement>(null);
  const visible = changes > 0;
  useLayoutEffect(() => {
    const element = bar.current;
    if (!visible || element === null) return;
    const root = document.documentElement;
    const update = () => {
      root.style.scrollPaddingBottom = `${Math.ceil(element.getBoundingClientRect().height) + 32}px`;
    };
    update();
    const observer = typeof ResizeObserver === "function" ? new ResizeObserver(update) : undefined;
    observer?.observe(element);
    return () => {
      observer?.disconnect();
      root.style.removeProperty("scroll-padding-bottom");
    };
  }, [visible]);

  const failed = status.kind === "failed" ? status.text : undefined;
  const saved = status.kind === "saved" && !visible ? status.text : undefined;
  return (
    <>
      <div role="status" className="text-sm empty:sr-only" data-save-status>
        {saved !== undefined && (
          <p className="flex items-start gap-2 break-words">
            <CircleCheckIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-success" />
            <span className="min-w-0">{saved}</span>
          </p>
        )}
      </div>
      {/* A failure that leaves nothing to save (a key locked meanwhile) stays
          readable after the bar hides. */}
      <div role="alert" className="text-sm empty:sr-only">
        {!visible && failed !== undefined && (
          <p className="flex items-start gap-2 break-words text-destructive">
            <CircleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
            <span className="min-w-0">{failed}</span>
          </p>
        )}
      </div>
      {visible && (
        <section
          ref={bar}
          aria-label={t`Unsaved changes`}
          className="sticky bottom-4 z-30 flex min-w-0 flex-col gap-2 rounded-xl border border-border-strong bg-popover px-4 py-3 shadow-lg"
          data-save-bar
        >
          <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
            <p className="min-w-0 text-sm font-medium break-words">
              <Plural value={changes} one="# unsaved change" other="# unsaved changes" />
            </p>
            <div className="flex flex-wrap items-center gap-2">
              <Button
                type="button"
                variant="ghost"
                onClick={onDiscard}
                aria-busy={pending}
                aria-disabled={pending}
              >
                <Trans>Discard</Trans>
              </Button>
              <Button type="button" onClick={onSave} aria-busy={pending} aria-disabled={pending}>
                {pending ? <Trans>Saving…</Trans> : (saveLabel ?? <Trans>Save</Trans>)}
              </Button>
            </div>
          </div>
          <div role="alert" className="text-sm empty:sr-only">
            {failed !== undefined && (
              <p className="flex items-start gap-2 break-words text-destructive">
                <CircleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
                <span className="min-w-0">{failed}</span>
              </p>
            )}
          </div>
        </section>
      )}
    </>
  );
}

/**
 * The save row of a form whose submit button is always shown (an editor that
 * also creates, a section of the admin server page): with unsaved changes it
 * sticks to the bottom of the viewport and says so, like `SettingsSaveBar`.
 * Children are the submit button first, then secondary actions; `status`
 * stays mounted (a live region) and hides while there are new changes. With
 * `keepRoom` it keeps a focused field clear of the bar (WCAG 2.4.11); a page
 * with several rows keeps the room once for all of them instead.
 */
export function SaveRow({
  dirty,
  dirtyText,
  status,
  keepRoom: keepRoomProp,
  className,
  children,
}: {
  dirty: boolean;
  /** Default: "Unsaved changes". */
  dirtyText?: ReactNode;
  status?: ReactNode;
  keepRoom?: boolean;
  className?: string;
  children: ReactNode;
}) {
  const keepRoom = keepRoomProp ?? true;
  const bar = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const element = bar.current;
    if (!keepRoom || !dirty || element === null) return;
    const root = document.documentElement;
    const update = () => {
      root.style.scrollPaddingBottom = `${Math.ceil(element.getBoundingClientRect().height) + 32}px`;
    };
    update();
    const observer = typeof ResizeObserver === "function" ? new ResizeObserver(update) : undefined;
    observer?.observe(element);
    return () => {
      observer?.disconnect();
      root.style.removeProperty("scroll-padding-bottom");
    };
  }, [dirty, keepRoom]);
  return (
    <div
      ref={bar}
      data-save-row=""
      data-dirty={dirty ? "true" : undefined}
      className={cn(
        "flex flex-wrap items-center gap-x-3 gap-y-2",
        className,
        dirty &&
          "sticky bottom-4 z-20 rounded-xl border border-border-strong bg-popover px-4 py-3 shadow-lg",
      )}
    >
      {children}
      {dirty && (
        <p className="text-sm text-muted-foreground">
          {dirtyText ?? <Trans>Unsaved changes</Trans>}
        </p>
      )}
      {status !== undefined && <div hidden={dirty}>{status}</div>}
    </div>
  );
}

/**
 * A nav target around content that brings its own section (a panel with its
 * own heading): the ID of its nav link and `tabIndex=-1` (MWG `scrollspy`).
 */
export function SettingsAnchor({ id, children }: { id: string; children: ReactNode }) {
  return (
    <div
      id={id}
      tabIndex={-1}
      className={cn("flex min-w-0 scroll-mt-6 flex-col gap-6", targetFocusClass)}
    >
      {children}
    </div>
  );
}
