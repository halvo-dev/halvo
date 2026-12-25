import { cva, type VariantProps } from "class-variance-authority"
import type * as React from "react"
import { type MapState, StateMark } from "@/components/ui/state-mark"
import { cn } from "@/lib/utils"

// TASK-0254/TASK-0262: the one badge of the app. Tones map to the semantic
// state tokens in styles.css (DESIGN.md "Status"), never to raw palette
// colours. The text always names the state; colour and the symbol only repeat
// it (WCAG 1.4.1). Long German labels wrap instead of overflowing at 320 px.
//
// A badge with `dot` is a state and is drawn the map way, a symbol plus its
// label on the bare surface; the tinted capsule of a server's state is
// `StateLabel variant="pill"`. A badge without `dot` is a quiet tag (roles,
// counts, kinds).
const badgeVariants = cva(
  "inline-flex max-w-full items-center gap-1.5 rounded-md border px-[7px] py-px text-xs leading-5 font-medium break-words [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-3",
  {
    variants: {
      tone: {
        neutral: "bg-secondary text-muted-foreground klarsicht:border-border-strong",
        success: "border-success-solid/25 bg-success-soft text-success",
        warning: "border-warning-solid/25 bg-warning-soft text-warning",
        danger: "border-danger-solid/25 bg-danger-soft text-destructive",
        info: "border-info-solid/25 bg-info-soft text-info",
      },
    },
    defaultVariants: { tone: "neutral" },
  }
)

type BadgeTone = NonNullable<VariantProps<typeof badgeVariants>["tone"]>

/** Which map symbol a tone draws (DESIGN.md "Status"). */
const toneState: Record<BadgeTone, MapState> = {
  success: "running",
  warning: "starting",
  info: "installing",
  danger: "error",
  neutral: "offline",
}

/** The label colour of a state badge: the symbol carries the hue, the label stays readable. */
const stateText: Record<BadgeTone, string> = {
  success: "text-foreground",
  warning: "text-foreground",
  info: "text-foreground",
  danger: "text-destructive",
  neutral: "text-muted-foreground",
}

/** A state's map symbol in a tone; decorative (the label carries the meaning). */
function StatusDot({
  tone: toneProp,
  pulse: pulseProp,
  className,
}: {
  tone?: BadgeTone
  /** A slow fade for transitional states (starting, installing); off under reduced motion. */
  pulse?: boolean
  className?: string
}) {
  const tone = toneProp ?? "neutral";
  const pulse = pulseProp ?? false;
  return (
    <StateMark state={toneState[tone]} pulse={pulse} className={className} />
  )
}

function Badge({
  className,
  tone,
  dot: dotProp,
  pulse: pulseProp,
  children,
  ...props
}: React.ComponentProps<"span"> &
  VariantProps<typeof badgeVariants> & {
    /** A state: leads with the tone's map symbol and drops the tag surface. */
    dot?: boolean
    pulse?: boolean
  }) {
  const dot = dotProp ?? false;
  const pulse = pulseProp ?? false;
  const resolved = tone ?? "neutral"
  if (dot) {
    return (
      <span
        data-slot="badge"
        data-tone={resolved}
        className={cn(
          "inline-flex max-w-full items-center gap-[7px] text-[13px] leading-5 font-medium break-words",
          stateText[resolved],
          className
        )}
        {...props}
      >
        <StatusDot tone={resolved} pulse={pulse} />
        {children}
      </span>
    )
  }
  return (
    <span
      data-slot="badge"
      data-tone={resolved}
      className={cn(badgeVariants({ tone }), className)}
      {...props}
    >
      {children}
    </span>
  )
}

export { Badge, StatusDot, badgeVariants, type BadgeTone }
