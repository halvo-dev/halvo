// Alpenglow: recent activity as a short list (dashboard, server list). Each
// row is a tinted icon tile, what happened, whom it concerns, and the time on
// the right; hairlines between rows. In a narrow card the time moves to the
// second line, so that a sentence keeps the whole width. `EventList` is a real list, so a screen
// reader hears how many events there are. The icon and its tint repeat what
// the title says and are decorative.
//
// A row that leads somewhere has a link as its `title`: the link covers the
// whole row (one target, one tab stop). A link in `subject` or `time` stays
// clickable above it.
import type { ComponentProps, ReactNode } from "react";
import { cn } from "@/lib/utils";

export type EventTone = "accent" | "success" | "warning" | "danger" | "info" | "neutral";

const TONES: Record<EventTone, string> = {
  accent: "bg-primary/10 text-primary",
  success: "bg-success-soft text-success",
  warning: "bg-warning-soft text-warning",
  danger: "bg-danger-soft text-destructive",
  info: "bg-info-soft text-info",
  neutral: "bg-secondary text-muted-foreground",
};

export function EventList({ className, children, ...props }: ComponentProps<"ul">) {
  return (
    <ul
      data-slot="event-list"
      className={cn("@container flex min-w-0 flex-col divide-y", className)}
      {...props}
    >
      {children}
    </ul>
  );
}

export function EventRow({
  icon,
  tone,
  title,
  subject,
  time,
  className,
}: {
  /** A lucide icon element; it is hidden from assistive technology. */
  icon: ReactNode;
  tone?: EventTone;
  /** What happened, as text or as the row's link. */
  title: ReactNode;
  /** The server, node or user it concerns. */
  subject?: ReactNode;
  /** When, as a `<time>` element. */
  time?: ReactNode;
  className?: string;
}) {
  return (
    <li
      data-slot="event-row"
      className={cn(
        "relative flex min-w-0 items-center gap-3 py-[9px] text-sm",
        // The title's link is the row's target; its focus ring frames the row.
        "[&_[data-event-title]_a]:after:absolute [&_[data-event-title]_a]:after:inset-0 [&_[data-event-title]_a]:hover:text-primary",
        "[&_[data-event-title]_a:focus-visible]:outline-none [&_[data-event-title]_a:focus-visible]:after:rounded-md [&_[data-event-title]_a:focus-visible]:after:outline-2 [&_[data-event-title]_a:focus-visible]:after:outline-solid [&_[data-event-title]_a:focus-visible]:after:outline-ring",
        className,
      )}
    >
      <span
        aria-hidden="true"
        className={cn(
          "grid size-[34px] shrink-0 place-items-center rounded-lg [&_svg:not([class*='size-'])]:size-4",
          TONES[tone ?? "neutral"],
        )}
      >
        {icon}
      </span>
      <div className="grid min-w-0 flex-1 @md:grid-cols-[minmax(0,1fr)_auto] @md:items-center @md:gap-x-3">
        <div data-event-title="" className="font-medium break-words">
          {title}
        </div>
        {(subject !== undefined || time !== undefined) && (
          <div className="mt-px min-w-0 text-[13px] leading-5 break-words text-muted-foreground @md:contents">
            {subject !== undefined && (
              <div
                className={cn(
                  "inline min-w-0 [&_a]:relative [&_a]:z-10",
                  time !== undefined && "after:mx-1.5 after:[content:'·'_/_''] @md:after:content-none",
                )}
              >
                {subject}
              </div>
            )}
            {time !== undefined && (
              <div className="inline-block text-xs whitespace-nowrap tabular-nums @md:col-start-2 @md:row-span-2 @md:row-start-1 [&_a]:relative [&_a]:z-10">
                {time}
              </div>
            )}
          </div>
        )}
      </div>
    </li>
  );
}
