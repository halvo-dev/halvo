// TASK-0293 (page audit P-10): the sections of the admin server page. Each
// section keeps its own save button, but reports whether it has unsaved
// changes: the section nav marks it, and its save row turns into a sticky bar
// at the bottom of the viewport. A sticky element only sticks inside its own
// section, so the bar shown is always the one of the section in view.

import { Trans } from "@lingui/react/macro";
import { ShieldIcon } from "lucide-react";
import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useId,
  useMemo,
  useState,
} from "react";
import { SaveRow, SettingsAnchor } from "@/components/layout/settings-layout";
import { useSaveRowInView } from "@/lib/action-focus";

type Report = (key: string, dirty: boolean) => void;

const SectionContext = createContext<{ section: string; report: Report } | undefined>(undefined);

/** The page's registry of sections with unsaved changes. */
export function useDirtySections(): { dirty: ReadonlySet<string>; report: Report } {
  const [keys, setKeys] = useState<ReadonlySet<string>>(new Set());
  const report = useCallback<Report>((key, dirty) => {
    setKeys((current) => {
      if (current.has(key) === dirty) return current;
      const next = new Set(current);
      if (dirty) next.add(key);
      else next.delete(key);
      return next;
    });
  }, []);
  const dirty = useMemo(
    () => new Set([...keys].map((key) => key.slice(0, key.indexOf("|")))),
    [keys],
  );
  // While a save row may stick to the bottom, a focused field must not hide
  // behind it (WCAG 2.4.11): keep room for the row when scrolling to focus.
  const anyDirty = keys.size > 0;
  useEffect(() => {
    if (!anyDirty) return;
    const root = document.documentElement;
    root.style.scrollPaddingBottom = "7rem";
    return () => {
      root.style.removeProperty("scroll-padding-bottom");
    };
  }, [anyDirty]);
  return { dirty, report };
}

/**
 * One nav target of the page. `danger` marks the danger zone (lifecycle:
 * suspend, transfer, delete). Only the panel that can lose data carries the
 * red border; moving a server keeps everything, so its panel stays plain.
 */
export function AdminServerSection({
  id,
  report,
  danger: dangerProp,
  title,
  description,
  children,
}: {
  id: string;
  report: Report;
  danger?: boolean;
  /** A heading of its own, for sections whose panels bring none. */
  title?: string;
  description?: ReactNode;
  children: ReactNode;
}) {
  const danger = dangerProp ?? false;
  const value = useMemo(() => ({ section: id, report }), [id, report]);
  const headingId = `${id}-title`;
  return (
    <SectionContext value={value}>
      <SettingsAnchor id={id}>
        {danger ? (
          <section
            aria-labelledby={headingId}
            data-danger-zone=""
            className="flex min-w-0 flex-col gap-5"
          >
            {title !== undefined && (
              <div className="flex max-w-prose flex-col gap-1">
                <h2 id={headingId} className="text-section break-words">
                  {title}
                </h2>
                {description !== undefined && (
                  <p className="text-sm break-words text-muted-foreground">{description}</p>
                )}
              </div>
            )}
            {children}
          </section>
        ) : (
          children
        )}
      </SettingsAnchor>
    </SectionContext>
  );
}

/** Reports a form's unsaved changes to its section (no-op outside a section). */
export function useSectionDirty(dirty: boolean) {
  const context = useContext(SectionContext);
  const own = useId();
  useEffect(() => {
    if (context === undefined) return;
    const key = `${context.section}|${own}`;
    context.report(key, dirty);
    return () => context.report(key, false);
  }, [context, own, dirty]);
}

/** The save row of a section form: `SaveRow`, the page keeps the room for it. */
export function AdminServerSaveRow({
  dirty,
  className,
  children,
}: {
  dirty: boolean;
  className?: string;
  children: ReactNode;
}) {
  useSaveRowInView(dirty);
  return (
    <SaveRow
      dirty={dirty}
      keepRoom={false}
      dirtyText={<Trans>Unsaved changes in this section</Trans>}
      {...(className !== undefined ? { className } : {})}
    >
      {children}
    </SaveRow>
  );
}

/** The quiet tag that marks what only admins see (TASK-0435 AC-01). */
export function AdminTag() {
  return (
    <span
      className="inline-flex shrink-0 items-center gap-1 rounded-full border px-2 py-0.5 text-xs font-medium text-muted-foreground"
      data-admin-tag=""
    >
      <ShieldIcon aria-hidden="true" className="size-3" />
      <Trans>Admin</Trans>
    </span>
  );
}
