import type { ReactNode } from "react";
import { InfoPopover } from "@/components/ui/info-popover";
import { BRAND_NAME } from "@/lib/brand";
import { headingFocusClass } from "@/lib/focus";
import { cn } from "@/lib/utils";

/**
 * The one-row page header (density rule 2, TASK-0302): title and short meta
 * on the left, the page's actions on the right. The description is one short
 * sentence; longer help goes into `info`, an info popover behind a small
 * button next to it (or next to the title without a description). No hero
 * blocks; 24 px to the content below.
 *
 * Pages that share tabs by route pass the tab row as `tabs` (TASK-0320): the
 * title row comes first, the tabs right under it, and the description and
 * the action of the current tab below the tabs. What changes from tab to tab
 * then never moves the tab row.
 */
export function PageHeader({
  title,
  meta,
  description,
  info,
  infoLabel,
  action,
  tabs,
}: {
  title: string;
  /** Short facts next to the title: a count, a state, an identifier. */
  meta?: ReactNode;
  /** One short sentence (≤ ~70 characters). */
  description?: ReactNode;
  /** Longer help, shown in a popover. */
  info?: ReactNode;
  /** Accessible name of the info button; defaults to "More information". */
  infoLabel?: string;
  action?: ReactNode;
  /** The tab row of a group of pages (`SectionTabs`). */
  tabs?: ReactNode;
}) {
  const infoButton =
    info !== undefined ? <InfoPopover label={infoLabel}>{info}</InfoPopover> : undefined;
  if (tabs !== undefined) {
    return (
      <div data-slot="page-header" data-tabbed="" className="mb-6 flex min-w-0 flex-col">
        <title>{`${title} · ${BRAND_NAME}`}</title>
        <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
          <h1
            tabIndex={-1}
            className={cn("text-title text-balance break-words", headingFocusClass)}
          >
            {title}
          </h1>
          {meta !== undefined && (
            <div data-slot="page-header-meta" className="text-sm text-muted-foreground">
              {meta}
            </div>
          )}
          {description === undefined && infoButton}
        </div>
        <div className="mt-3 min-w-0">{tabs}</div>
        {(description !== undefined || action !== undefined) && (
          <div
            data-slot="page-header-intro"
            className="mt-4 flex flex-wrap items-center justify-between gap-x-6 gap-y-3"
          >
            {description !== undefined && (
              <div className="flex min-w-0 items-center gap-1">
                <p className="max-w-[70ch] text-sm break-words text-muted-foreground">
                  {description}
                </p>
                {infoButton}
              </div>
            )}
            {action !== undefined && (
              <div className="ml-auto flex max-w-full shrink-0 flex-wrap items-center gap-2">
                {action}
              </div>
            )}
          </div>
        )}
      </div>
    );
  }
  return (
    <div
      data-slot="page-header"
      className="mb-6 flex flex-wrap items-start justify-between gap-x-6 gap-y-3"
    >
      <div className="flex min-w-0 flex-col gap-1">
        <title>{`${title} · ${BRAND_NAME}`}</title>
        <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
          <h1
            tabIndex={-1}
            className={cn("text-title text-balance break-words", headingFocusClass)}
          >
            {title}
          </h1>
          {meta !== undefined && (
            <div data-slot="page-header-meta" className="text-sm text-muted-foreground">
              {meta}
            </div>
          )}
          {description === undefined && infoButton}
        </div>
        {description !== undefined && (
          <div className="flex min-w-0 items-center gap-1">
            <p className="max-w-[70ch] text-sm text-muted-foreground">{description}</p>
            {infoButton}
          </div>
        )}
      </div>
      {action !== undefined && (
        <div className="flex max-w-full shrink-0 flex-wrap items-center gap-2">{action}</div>
      )}
    </div>
  );
}
