import { type RefCallback, useCallback, useState } from "react"
import type { ClassValue } from "clsx"
import { cn } from "@/lib/utils"

// TASK-0302: the shared frame of Dialog and AlertDialog, after
// docs/design/density-and-layout.md rule 7. Three widths only, chosen by
// content: `sm` 400 px (confirmations, one or two fields), `md` 560 px
// (default, short forms up to ~6 fields), `lg` 720 px (grouped forms,
// previews). Anything longer is a SideSheet or its own page.

export type DialogSize = "sm" | "md" | "lg"

const sizeClass: Record<DialogSize, string> = {
  sm: "sm:max-w-[25rem]",
  md: "sm:max-w-[35rem]",
  lg: "sm:max-w-[45rem]",
}

/**
 * The popup: content-fit height capped at min(85dvh, 720px). Header (the
 * title) and footer stick while only the content between them scrolls, so a
 * long form keeps its name and its actions in view; `scroll-padding` keeps a
 * focused field clear of both (WCAG 2.4.11). Below `sm` it is a bottom sheet
 * with the same rules, clear of the home indicator. `overscroll-contain` keeps
 * scrolling from chaining to the page (MWG `prevent-page-scroll-under-modal-dialog`).
 */
export function dialogPopupClass(size: DialogSize, className?: ClassValue): string {
  return cn(
    "fixed inset-x-0 bottom-0 z-50 flex max-h-[min(85dvh,720px)] w-full flex-col gap-4 overflow-y-auto overscroll-contain rounded-t-xl border border-b-0 border-border-strong bg-popover text-sm text-popover-foreground shadow-lg outline-none",
    "[--dialog-pad:1rem] [--dialog-pad-end:max(1rem,env(safe-area-inset-bottom))] px-(--dialog-pad) pt-(--dialog-pad) pb-(--dialog-pad-end) scroll-pt-16 scroll-pb-24",
    "sm:inset-x-auto sm:top-1/2 sm:bottom-auto sm:left-1/2 sm:w-[calc(100vw-2rem)] sm:-translate-x-1/2 sm:-translate-y-1/2 sm:rounded-xl sm:border-b sm:[--dialog-pad-end:1.5rem] sm:[--dialog-pad:1.5rem]",
    sizeClass[size],
    "data-open:animate-in data-open:fade-in-0 data-closed:animate-out data-closed:fade-out-0 max-sm:data-open:slide-in-from-bottom-8 max-sm:data-closed:slide-out-to-bottom-8 sm:data-open:zoom-in-95 sm:data-closed:zoom-out-95 motion-reduce:animate-none",
    className
  )
}

export const dialogBackdropClass =
  "fixed inset-0 z-50 overflow-hidden overscroll-contain bg-[rgb(4_7_9/0.6)] backdrop-blur-[2px] data-open:animate-in data-open:fade-in-0 data-closed:animate-out data-closed:fade-out-0 motion-reduce:animate-none"

/**
 * The title row sticks to the top of the popup. It reaches into the popup's
 * top padding so scrolled content passes under a solid surface, not through
 * the gap above it; sticky offsets count from the padding edge, hence the
 * negative `top`. One line where it fits; long German titles wrap.
 */
export const dialogTitleClass =
  "sticky -top-(--dialog-pad) z-10 -mt-(--dialog-pad) bg-popover pt-(--dialog-pad) pb-1 text-base font-semibold tracking-[-0.01em] break-words"

export const dialogDescriptionClass = "max-w-[70ch] text-sm break-words text-muted-foreground"

/**
 * The action row sticks to the bottom and reaches into the bottom padding.
 * While the popup scrolls (`data-overflowing`) a hairline separates it from
 * the content passing beneath.
 */
export const dialogFooterClass =
  "sticky -bottom-(--dialog-pad-end) z-10 -mb-(--dialog-pad-end) flex flex-col-reverse gap-2 border-t border-transparent bg-popover pt-3 pb-(--dialog-pad-end) sm:flex-row sm:justify-end in-data-overflowing:border-border"

/**
 * Marks the popup with `data-overflowing` while its content is taller than
 * it, so the footer can draw its hairline. Without ResizeObserver (jsdom) the
 * flag stays off.
 */
export function useOverflowing<T extends HTMLElement>(): [RefCallback<T>, boolean] {
  const [overflowing, setOverflowing] = useState(false)
  const ref = useCallback((element: T | null) => {
    if (element === null || typeof ResizeObserver !== "function") return
    const update = () => setOverflowing(element.scrollHeight > element.clientHeight + 1)
    const observer = new ResizeObserver(update)
    observer.observe(element)
    for (const child of Array.from(element.children)) observer.observe(child)
    update()
    return () => observer.disconnect()
  }, [])
  return [ref, overflowing]
}
