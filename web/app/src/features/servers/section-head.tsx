import type { ReactNode, Ref } from "react";
import { InfoPopover } from "@/components/ui/info-popover";
import { headingFocusClass } from "@/lib/focus";
import { cn } from "@/lib/utils";

/**
 * The head of a server tab, the same on every tab: the title with the
 * explanation behind an info button, what there is of it, and the tab's action
 * on the right.
 * On phones the action stands below, at its natural width.
 */
export function SectionHead({
  id,
  headingRef,
  title,
  count,
  aboutLabel,
  about,
  action,
}: {
  id: string;
  /** Makes the heading a target of the focus, e.g. after the last row was removed. */
  headingRef?: Ref<HTMLHeadingElement>;
  title: string;
  /** The amount or the limit, e.g. "3 of 5 databases used". */
  count?: ReactNode;
  /** Names the info button, e.g. "About backups". */
  aboutLabel?: string;
  about?: ReactNode;
  action?: ReactNode;
}) {
  return (
    <div
      data-slot="section-head"
      className="flex min-w-0 flex-col gap-3 sm:flex-row sm:items-center sm:justify-between sm:gap-x-6"
    >
      {/* The info button's own box is taller than the line on touch screens. */}
      <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-sm [&>[data-slot=info-popover-trigger]]:-ml-1.5 pointer-coarse:[&>[data-slot=info-popover-trigger]]:-mx-2 pointer-coarse:[&>[data-slot=info-popover-trigger]]:-my-2">
        <h2
          id={id}
          ref={headingRef}
          tabIndex={headingRef !== undefined ? -1 : undefined}
          className={cn("text-section", headingRef !== undefined && headingFocusClass)}
        >
          {title}
        </h2>
        {about !== undefined && (
          <InfoPopover label={aboutLabel}>
            <div className="max-w-[60ch]">{about}</div>
          </InfoPopover>
        )}
        {count}
      </div>
      {action !== undefined && action !== false && action !== null && (
        <div className="flex min-w-0 shrink-0 flex-col items-start gap-1 sm:max-w-[60%] sm:items-end sm:text-right">
          {action}
        </div>
      )}
    </div>
  );
}
