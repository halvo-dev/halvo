import type * as React from "react"
import { useState } from "react"
import { cn } from "@/lib/utils"

// TASK-0262: states are drawn as map symbols, so a
// state never depends on colour alone (WCAG 1.4.1). Each shape is distinct in
// greyscale: a filled dot, a half-filled circle (echoing the half-circle logo
// direction of ADR-0032), a dashed ring, a crossed square and an empty ring.
// The symbol is always decorative; the visible label names the state.

type MapState = "running" | "starting" | "installing" | "error" | "offline"

const stateColor: Record<MapState, string> = {
  running: "text-success-solid",
  starting: "text-warning-solid",
  installing: "text-info-solid",
  error: "text-danger-solid",
  offline: "text-neutral-solid",
}

/** The symbol alone, 12 px on a 12-unit grid (TASK-0262). */
function StateMark({
  state,
  pulse: pulseProp,
  className,
}: {
  state: MapState
  /** A slow fade for transitional states; off under reduced motion. */
  pulse?: boolean | undefined
  className?: string | undefined
}) {
  const pulse = pulseProp ?? false;
  // TASK-0272 AC-03: a mark whose state changes while it is on screen
  // (starting → running) settles in once (180 ms, transform and opacity); a
  // first render never animates, so a page full of rows stays still. The
  // previous state is kept as state, React's pattern for "changed since the
  // last render"; the key remounts the SVG so the entry runs again.
  const [shown, setShown] = useState(state)
  const [changed, setChanged] = useState(false)
  if (shown !== state) {
    setShown(state)
    setChanged(true)
  }
  return (
    <svg
      key={state}
      viewBox="0 0 12 12"
      aria-hidden="true"
      focusable="false"
      data-slot="state-mark"
      data-state={state}
      data-changed={changed ? "" : undefined}
      className={cn(
        "size-3 shrink-0",
        stateColor[state],
        changed && pulse
          ? "animate-[state-in_180ms_var(--ease-out),state-pulse_1.8s_ease-in-out_180ms_infinite] motion-reduce:animate-none"
          : changed
            ? "animate-state-in motion-reduce:animate-none"
            : pulse && "animate-state-pulse motion-reduce:animate-none",
        className
      )}
    >
      {state === "running" && <circle cx="6" cy="6" r="4.5" fill="currentColor" />}
      {state === "starting" && (
        <>
          <circle cx="6" cy="6" r="4.25" fill="none" stroke="currentColor" strokeWidth="1.5" />
          <path d="M6 1.75a4.25 4.25 0 0 1 0 8.5z" fill="currentColor" />
        </>
      )}
      {state === "installing" && (
        <circle
          cx="6"
          cy="6"
          r="4.25"
          fill="none"
          stroke="currentColor"
          strokeWidth="1.5"
          strokeDasharray="2.2 1.6"
        />
      )}
      {state === "error" && (
        <>
          <path d="M2 2h8v8H2z" fill="currentColor" />
          <path
            d="m4.2 4.2 3.6 3.6M7.8 4.2 4.2 7.8"
            className="stroke-on-solid"
            strokeWidth="1.4"
          />
        </>
      )}
      {state === "offline" && (
        <circle cx="6" cy="6" r="4.25" fill="none" stroke="currentColor" strokeWidth="1.5" />
      )}
    </svg>
  )
}

const labelColor: Record<MapState, string> = {
  running: "text-foreground",
  starting: "text-foreground",
  installing: "text-foreground",
  error: "text-destructive",
  offline: "text-muted-foreground",
}

/**
 * The tinted capsule of a state (Alpenglow); each pair is contrast-checked. The
 * tints are close to the page and to a hovered row, so a fine line in the
 * state's colour draws the capsule on every ground, without taking space.
 */
const pillColor: Record<MapState, string> = {
  running: "bg-success-soft text-success",
  starting: "bg-warning-soft text-warning",
  installing: "bg-info-soft text-info",
  error: "bg-danger-soft text-destructive",
  offline: "bg-secondary text-muted-foreground",
}

/**
 * Symbol plus label, the one way to show a state in a row, a header or a
 * legend. The label is required: it is what assistive technology reads.
 * `variant="pill"` sets it in a tinted capsule (server rows and the server
 * header); the map symbol stays, so the state never depends on the tint.
 */
function StateLabel({
  state,
  pulse,
  variant,
  className,
  children,
  ...props
}: React.ComponentProps<"span"> & {
  state: MapState
  pulse?: boolean | undefined
  variant?: "plain" | "pill" | undefined
}) {
  const pill = variant === "pill"
  return (
    <span
      data-slot="state-label"
      data-variant={pill ? "pill" : undefined}
      className={cn(
        "inline-flex max-w-full items-center gap-[7px] text-[13px] leading-5 font-medium",
        // A pill is as wide as its words. Where the place is narrower the words
        // wrap inside it, never past its edge; a column that shows states is
        // wide enough for one line at the usual widths.
        pill
          ? ["rounded-[14px] px-2.5 py-1 break-words inset-ring inset-ring-current/25", pillColor[state]]
          : ["break-words", labelColor[state]],
        className
      )}
      {...props}
    >
      <StateMark
        state={state}
        pulse={pulse ?? state === "starting"}
        className={pill ? "size-2.5" : undefined}
      />
      <span className="min-w-0">{children}</span>
    </span>
  )
}

export { StateLabel, StateMark, type MapState }
