import { ChevronRightIcon } from "lucide-react"
import type * as React from "react"
import { useState } from "react"
import type { VariantProps } from "class-variance-authority"
import { alertToneVariants } from "@/components/ui/alert"
import { cn } from "@/lib/utils"

/**
 * The compact notice (density rule 10, docs/design/density-and-layout.md):
 * icon, a one-line title, one short sentence, actions, and longer help behind
 * a native details disclosure that is closed by default. Same tinted surfaces
 * as Alert.
 *
 * No live region by default: a static hint must not interrupt. Pass
 * `role="alert"` for an error that appears after an action or a failed load;
 * the title and the sentence are announced, the closed details are not.
 *
 * The disclosure is uncontrolled (`defaultDetailsOpen`) or controlled
 * (`detailsOpen` + `onDetailsOpenChange`); the callback fires on user toggles
 * (summary click, Enter/Space, find-in-page), not on the initial open.
 */
function Callout({
  className,
  variant,
  icon,
  title,
  description,
  actions,
  details,
  detailsLabel,
  detailsOpen,
  defaultDetailsOpen,
  onDetailsOpenChange,
  ...props
}: Omit<React.ComponentProps<"div">, "title" | "children"> &
  VariantProps<typeof alertToneVariants> & {
    /** A decorative lucide icon; give it `aria-hidden="true"`. */
    icon: React.ReactElement
    /** One line: what is wrong or what this is about. */
    title: React.ReactNode
    /** One short sentence: the cause or the next step. Stays visible. */
    description?: React.ReactNode
    /** Buttons or links, primary first. */
    actions?: React.ReactNode
    /** Longer help: explanation, steps, commands. Collapsed by default. */
    details?: React.ReactNode
    /** The summary text of the disclosure, e.g. "How to fix this". */
    detailsLabel?: React.ReactNode
    detailsOpen?: boolean
    defaultDetailsOpen?: boolean
    onDetailsOpenChange?: (open: boolean) => void
  }) {
  const [uncontrolledOpen, setUncontrolledOpen] = useState(defaultDetailsOpen ?? false)
  const open = detailsOpen ?? uncontrolledOpen
  // TASK-0311: the callout is a size container and its content grid places
  // the actions by the callout's own width, not the viewport's: beside the
  // text from 36rem (at most half the width), below it in a narrow column, so
  // a long action label can never starve the text (TASK-0309). The tone sits
  // on both elements because its child selectors (icon colour, sentence
  // colour) address the grid's children.
  return (
    <div
      data-slot="callout"
      className={cn(
        "@container/callout w-full rounded-xl border px-4 py-3 text-start text-sm",
        alertToneVariants({ variant }),
        className
      )}
      {...props}
    >
      <div
        data-slot="callout-grid"
        className={cn(
          "grid grid-cols-[auto_minmax(0,1fr)] items-start gap-x-3 gap-y-1 @xl/callout:grid-cols-[auto_minmax(0,1fr)_fit-content(50%)]",
          "*:[svg]:col-start-1 *:[svg]:row-start-1 *:[svg]:mt-0.5 *:[svg:not([class*='size-'])]:size-4",
          alertToneVariants({ variant })
        )}
      >
        {icon}
        <div
          data-slot="callout-title"
          className="col-start-2 min-w-0 font-semibold break-words text-balance"
        >
          {title}
        </div>
        {description !== undefined && (
          <div
            data-slot="alert-description"
            className="col-start-2 min-w-0 break-words text-muted-foreground"
          >
            {description}
          </div>
        )}
        {actions !== undefined && (
          <div
            data-slot="callout-actions"
            className="col-start-2 mt-1 flex min-w-0 flex-wrap gap-2 @xl/callout:col-start-3 @xl/callout:row-span-2 @xl/callout:row-start-1 @xl/callout:mt-0 @xl/callout:justify-end @xl/callout:self-center"
          >
            {actions}
          </div>
        )}
        {details !== undefined && (
          <details
            data-slot="callout-details"
            className="group/callout col-start-2 min-w-0 @xl/callout:col-span-2"
            open={open}
            onToggle={(event) => {
              const next = event.currentTarget.open
              // The toggle event also follows a programmatic open (initial
              // render); only a change against our state is the user's.
              if (next === open) return
              if (detailsOpen === undefined) setUncontrolledOpen(next)
              onDetailsOpenChange?.(next)
            }}
          >
            <summary className="inline-flex min-h-6 cursor-pointer list-none items-center gap-1 rounded-sm font-medium text-foreground underline-offset-3 hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring focus-visible:outline-solid pointer-coarse:min-h-11 [&::-webkit-details-marker]:hidden">
              <ChevronRightIcon
                aria-hidden="true"
                className="size-4 shrink-0 transition-transform duration-200 group-open/callout:rotate-90 motion-reduce:transition-none"
              />
              {detailsLabel}
            </summary>
            <div
              data-slot="callout-details-body"
              className="mt-2 flex min-w-0 flex-col items-start gap-3 text-foreground"
            >
              {details}
            </div>
          </details>
        )}
      </div>
    </div>
  )
}

export { Callout }
