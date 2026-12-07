import type * as React from "react"
import { EmptyStateArt, type VignetteKind } from "@/components/illustrations/relief-vignette"
import { cn } from "@/lib/utils"

// TASK-0254: the one empty state of the app. It says what will appear here
// and offers the next step. TASK-0262 (Nachtrelief): an unmapped area, a
// dashed sunken field with the text set from the left like the rest of the
// page; the icon sits small and quiet on the heading line. TASK-0272: with a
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
    <div className="flex min-w-0 flex-col items-start gap-2">
      <div className="flex min-w-0 items-center gap-2.5">
        {icon !== undefined && vignette === undefined && (
          <span
            aria-hidden="true"
            className="flex shrink-0 text-muted-foreground [&_svg:not([class*='size-'])]:size-[1.125rem]"
          >
            {icon}
          </span>
        )}
        <Title className="text-section break-words">{title}</Title>
      </div>
      {description !== undefined && (
        <p className="max-w-[52ch] text-sm hyphens-manual text-muted-foreground">{description}</p>
      )}
      {action !== undefined && <div className="mt-2 flex flex-wrap gap-2">{action}</div>}
    </div>
  )
  return (
    <div
      data-slot="empty-state"
      data-vignette-kind={vignette}
      className={cn(
        "flex rounded-xl border border-dashed border-border-strong bg-subtle px-5 py-6 sm:px-6",
        vignette === undefined
          ? "flex-col items-start gap-2"
          : "flex-col items-start gap-3 sm:flex-row sm:items-center sm:gap-6",
        className
      )}
      {...props}
    >
      {vignette !== undefined && <EmptyStateArt kind={vignette} />}
      {text}
    </div>
  )
}

export { EmptyState }
