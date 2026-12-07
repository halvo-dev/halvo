"use client"

import { Dialog as DialogPrimitive } from "@base-ui/react/dialog"
import { useLingui } from "@lingui/react/macro"
import { XIcon } from "lucide-react"
import * as React from "react"
import { cn } from "@/lib/utils"
import { buttonVariants } from "./button"
import { useOverflowing } from "./dialog-layout"

// TASK-0302 (density rule 7): details, logs, long or multi-step forms and
// filters open in a side sheet instead of a large modal. A Base UI Dialog
// anchored to the right edge, full height: focus is trapped inside, Escape
// and the backdrop close it, focus returns to the trigger or to
// `finalFocus`. Header and footer stay put; only the body scrolls. On phones
// it takes the full width.

type SideSheetSize = "sm" | "md" | "lg"

// 480 / 560 / 640 px, never wider than the viewport minus a strip of the page.
const sizeClass: Record<SideSheetSize, string> = {
  sm: "sm:max-w-[min(30rem,calc(100vw-3rem))]",
  md: "sm:max-w-[min(35rem,calc(100vw-3rem))]",
  lg: "sm:max-w-[min(40rem,calc(100vw-3rem))]",
}

interface SheetDirtyApi {
  /** A field inside changed (an input or change event). */
  touch: () => void
  /** The form's own answer; undefined goes back to the automatic detection. */
  report: (dirty: boolean | undefined) => void
}
const SheetTouchContext = React.createContext<SheetDirtyApi | undefined>(undefined)

/**
 * For a form that knows exactly whether it has unsaved changes (it stays open
 * after saving): reports that to its sheet instead of "a field changed".
 */
function useSheetDirty(dirty: boolean) {
  const api = React.useContext(SheetTouchContext)
  React.useEffect(() => {
    api?.report(dirty)
    return () => api?.report(undefined)
  }, [api, dirty])
}

/**
 * Unsaved changes (TASK-0314, patterns.md "Edit flow"): once a field inside
 * the sheet changed, closing it (Escape, the backdrop, the close button, a
 * `SideSheetClose` Cancel) asks "Discard your unsaved changes?" first, like
 * the page forms. Opening starts clean; a sheet that closes itself after
 * saving (`open` set to false) never asks. `dirty` (or `useSheetDirty` inside)
 * replaces the automatic detection where the form knows better (the webhook editor compares with the
 * saved draft); `dirty={false}` turns it off for sheets without a form.
 */
function SideSheet({
  dirty,
  open,
  onOpenChange,
  ...props
}: DialogPrimitive.Root.Props & { dirty?: boolean }) {
  const { t } = useLingui()
  const [touched, setTouched] = React.useState(false)
  const [reported, setReported] = React.useState<boolean | undefined>(undefined)
  // A controlled sheet that opens or closes starts clean.
  const [seenOpen, setSeenOpen] = React.useState(open)
  if (open !== seenOpen) {
    setSeenOpen(open)
    setTouched(false)
  }
  const unsaved = dirty ?? reported ?? touched
  const api = React.useMemo<SheetDirtyApi>(
    () => ({ touch: () => setTouched(true), report: setReported }),
    []
  )
  return (
    <SheetTouchContext value={api}>
      <DialogPrimitive.Root
        data-slot="side-sheet"
        {...(open !== undefined ? { open } : {})}
        onOpenChange={(next, details) => {
          if (!next && unsaved && !window.confirm(t`Discard your unsaved changes?`)) {
            details.cancel()
            return
          }
          if (next) setTouched(false)
          onOpenChange?.(next, details)
        }}
        {...props}
      />
    </SheetTouchContext>
  )
}

function SideSheetTrigger({ ...props }: DialogPrimitive.Trigger.Props) {
  return <DialogPrimitive.Trigger data-slot="side-sheet-trigger" {...props} />
}

function SideSheetContent({
  className,
  children,
  size: sizeProp,
  keepMounted: keepMountedProp,
  ...props
}: DialogPrimitive.Popup.Props & { size?: SideSheetSize; keepMounted?: boolean }) {
  const size = sizeProp ?? "md"
  const keepMounted = keepMountedProp ?? false
  const touch = React.useContext(SheetTouchContext)?.touch
  return (
    <DialogPrimitive.Portal keepMounted={keepMounted}>
      <DialogPrimitive.Backdrop
        data-slot="side-sheet-backdrop"
        className="fixed inset-0 z-50 overflow-hidden overscroll-contain bg-[rgb(4_7_9/0.45)] data-open:animate-in data-open:fade-in-0 data-closed:animate-out data-closed:fade-out-0 motion-reduce:animate-none"
      />
      <DialogPrimitive.Popup
        onInputCapture={touch}
        onChangeCapture={touch}
        data-slot="side-sheet-content"
        data-size={size}
        className={cn(
          "fixed inset-y-0 right-0 z-50 flex h-dvh w-full flex-col border-border-strong bg-popover text-sm text-popover-foreground shadow-lg outline-none sm:border-l",
          sizeClass[size],
          "data-open:animate-in data-open:slide-in-from-right-8 data-open:fade-in-0 data-closed:animate-out data-closed:slide-out-to-right-8 data-closed:fade-out-0 motion-reduce:animate-none",
          className
        )}
        {...props}
      >
        {children}
      </DialogPrimitive.Popup>
    </DialogPrimitive.Portal>
  )
}

/** Title row with the close button; pass the title (and description) as children. */
function SideSheetHeader({ className, children, ...props }: React.ComponentProps<"div">) {
  const { t } = useLingui()
  return (
    <div
      data-slot="side-sheet-header"
      className={cn("flex shrink-0 items-start gap-3 border-b px-5 pt-[max(1rem,env(safe-area-inset-top))] pb-4", className)}
      {...props}
    >
      <div className="flex min-w-0 flex-1 flex-col gap-1">{children}</div>
      <DialogPrimitive.Close
        data-slot="side-sheet-close"
        aria-label={t`Close`}
        className={cn(buttonVariants({ variant: "ghost", size: "icon" }), "-mt-1 -mr-2 shrink-0")}
      >
        <XIcon aria-hidden="true" />
      </DialogPrimitive.Close>
    </div>
  )
}

function SideSheetTitle({ className, ...props }: DialogPrimitive.Title.Props) {
  return (
    <DialogPrimitive.Title
      data-slot="side-sheet-title"
      className={cn("text-base font-semibold tracking-[-0.01em] break-words", className)}
      {...props}
    />
  )
}

function SideSheetDescription({ className, ...props }: DialogPrimitive.Description.Props) {
  return (
    <DialogPrimitive.Description
      data-slot="side-sheet-description"
      className={cn("max-w-[70ch] text-sm break-words text-muted-foreground", className)}
      {...props}
    />
  )
}

/**
 * The scrolling part. While it overflows it is a keyboard stop, so a sheet
 * of read-only details scrolls with the arrow keys (as `TableFrame` does).
 */
function SideSheetBody({ className, tabIndex, ...props }: React.ComponentProps<"div">) {
  const [ref, overflowing] = useOverflowing<HTMLDivElement>()
  return (
    <div
      ref={ref}
      data-slot="side-sheet-body"
      tabIndex={tabIndex ?? (overflowing ? 0 : undefined)}
      className={cn(
        "flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto overscroll-contain px-5 py-4 outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset",
        className
      )}
      {...props}
    />
  )
}

function SideSheetFooter({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="side-sheet-footer"
      className={cn(
        "flex shrink-0 flex-col-reverse gap-2 border-t px-5 pt-3 pb-[max(0.75rem,env(safe-area-inset-bottom))] sm:flex-row sm:justify-end",
        className
      )}
      {...props}
    />
  )
}

function SideSheetClose({ ...props }: DialogPrimitive.Close.Props) {
  return <DialogPrimitive.Close data-slot="side-sheet-close" {...props} />
}

export type { SideSheetSize }
export {
  SideSheet,
  SideSheetTrigger,
  SideSheetContent,
  SideSheetHeader,
  SideSheetTitle,
  SideSheetDescription,
  SideSheetBody,
  SideSheetFooter,
  SideSheetClose,
  useSheetDirty,
}
