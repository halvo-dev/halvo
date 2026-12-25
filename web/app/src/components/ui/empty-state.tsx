import type * as React from "react"
import { EmptyStateArt, type VignetteKind } from "@/components/illustrations/relief-vignette"
import { cn } from "@/lib/utils"

// TASK-0254: the one empty state of the app. It says what will appear here
// and offers the next step. Alpenglow: a panel like the list it stands in
// for, with the text set from the left like the rest of the page; the icon
// sits in a quiet tile beside the text (above it on phones). TASK-0272: with a
// `vignette`, a small contour island with a map symbol sits beside the text
// (above it on phones) instead of the icon; it is decorative, the heading and
// the text stay the message.

function EmptyState({
  icon,
  vignette,
  title,
  titleAs: titleAsProp,
  description,
  action,
  className,
  ...props
}: Omit<React.ComponentProps<"div">, "title"> & {
  icon?: React.ReactNode
  /** The spot art of this place; replaces `icon`. */
  vignette?: VignetteKind
  title: React.ReactNode
  titleAs?: "h2" | "h3"
  description?: React.ReactNode
  action?: React.ReactNode
}) {
  const Title = titleAsProp ?? "h2";
  const text = (
    <div className="flex min-w-0 flex-col items-start gap-1.5">
      <Title className="text-section break-words">{title}</Title>
      {description !== undefined && (
        <p className="max-w-[52ch] text-sm hyphens-manual text-muted-foreground">{description}</p>
      )}
      {action !== undefined && (
        // A long (German) label wraps on phones instead of widening the page.
        <div className="mt-2 flex max-w-full flex-wrap gap-2 max-sm:[&_[data-slot=button]]:h-auto max-sm:[&_[data-slot=button]]:min-h-10 max-sm:[&_[data-slot=button]]:max-w-full max-sm:[&_[data-slot=button]]:shrink max-sm:[&_[data-slot=button]]:whitespace-normal">
          {action}
        </div>
      )}
    </div>
  )
  return (
    <div
      data-slot="empty-state"
      data-vignette-kind={vignette}
      className={cn(
        "flex rounded-xl border bg-card px-5 py-6 sm:px-6 sm:py-7",
        vignette === undefined
          ? "flex-col items-start gap-3 sm:flex-row sm:gap-4"
          : "flex-col items-start gap-3 sm:flex-row sm:items-center sm:gap-6",
        className
      )}
      {...props}
    >
      {vignette !== undefined && <EmptyStateArt kind={vignette} />}
      {icon !== undefined && vignette === undefined && (
        <span
          aria-hidden="true"
          className="grid size-10 shrink-0 place-items-center rounded-lg bg-secondary text-muted-foreground [&_svg:not([class*='size-'])]:size-5"
        >
          {icon}
        </span>
      )}
      {text}
    </div>
  )
}

export { EmptyState }
