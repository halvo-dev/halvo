"use client"

import type * as React from "react"
import { Dialog as DialogPrimitive } from "@base-ui/react/dialog"
import { cn } from "@/lib/utils"
import {
  type DialogSize,
  dialogBackdropClass,
  dialogDescriptionClass,
  dialogFooterClass,
  dialogPopupClass,
  dialogTitleClass,
  useOverflowing,
} from "./dialog-layout"
import { useMergedRef } from "./merged-ref"

// A modal form dialog on Base UI's Dialog, styled like alert-dialog.tsx: focus
// trapped inside, Escape and the backdrop close it, focus returns to the
// trigger or to `finalFocus` (05 §3).

function Dialog({ ...props }: DialogPrimitive.Root.Props) {
  return <DialogPrimitive.Root data-slot="dialog" {...props} />
}

function DialogTrigger({ ...props }: DialogPrimitive.Trigger.Props) {
  return <DialogPrimitive.Trigger data-slot="dialog-trigger" {...props} />
}

// `keepMounted` keeps the content (and the state of its forms) while the
// dialog is hidden, e.g. while the sudo dialog asks in between (SPEC-0009 D9).
// `size` picks one of the three widths of density rule 7 (dialog-layout.ts).
function DialogContent({
  className,
  children,
  keepMounted: keepMountedProp,
  size: sizeProp,
  ref,
  ...props
}: DialogPrimitive.Popup.Props & { keepMounted?: boolean; size?: DialogSize }) {
  const size = sizeProp ?? "md"
  const keepMounted = keepMountedProp ?? false
  const [overflowRef, overflowing] = useOverflowing<HTMLDivElement>()
  const mergedRef = useMergedRef(ref, overflowRef)
  return (
    <DialogPrimitive.Portal keepMounted={keepMounted}>
      <DialogPrimitive.Backdrop data-slot="dialog-backdrop" className={dialogBackdropClass} />
      <DialogPrimitive.Popup
        ref={mergedRef}
        data-slot="dialog-content"
        data-size={size}
        data-overflowing={overflowing ? "" : undefined}
        className={dialogPopupClass(size, className)}
        {...props}
      >
        {children}
      </DialogPrimitive.Popup>
    </DialogPrimitive.Portal>
  )
}

function DialogTitle({ className, ...props }: DialogPrimitive.Title.Props) {
  return (
    <DialogPrimitive.Title
      data-slot="dialog-title"
      className={cn(dialogTitleClass, className)}
      {...props}
    />
  )
}

function DialogDescription({ className, ...props }: DialogPrimitive.Description.Props) {
  return (
    <DialogPrimitive.Description
      data-slot="dialog-description"
      className={cn(dialogDescriptionClass, className)}
      {...props}
    />
  )
}

function DialogFooter({ className, ...props }: React.ComponentProps<"div">) {
  return <div data-slot="dialog-footer" className={cn(dialogFooterClass, className)} {...props} />
}

function DialogClose({ ...props }: DialogPrimitive.Close.Props) {
  return <DialogPrimitive.Close data-slot="dialog-close" {...props} />
}

export type { DialogSize }
export { Dialog, DialogTrigger, DialogContent, DialogTitle, DialogDescription, DialogFooter, DialogClose }
