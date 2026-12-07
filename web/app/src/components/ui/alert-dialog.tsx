"use client"

import type * as React from "react"
import { AlertDialog as AlertDialogPrimitive } from "@base-ui/react/alert-dialog"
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

// A confirmation dialog on Base UI's AlertDialog: modal, focus trapped inside,
// Escape closes it, focus returns to the trigger (05 §3). Rendered into <body>
// as a dialog, which axe treats as its own landmark-free context.

function AlertDialog({ ...props }: AlertDialogPrimitive.Root.Props) {
  return <AlertDialogPrimitive.Root data-slot="alert-dialog" {...props} />
}

function AlertDialogTrigger({ ...props }: AlertDialogPrimitive.Trigger.Props) {
  return <AlertDialogPrimitive.Trigger data-slot="alert-dialog-trigger" {...props} />
}

// `size` defaults to `sm`: a confirmation is a sentence and two buttons
// (density rule 7); a confirmation with a typed check may take `md`.
function AlertDialogContent({
  className,
  children,
  size: sizeProp,
  ref,
  ...props
}: AlertDialogPrimitive.Popup.Props & { size?: DialogSize }) {
  const size = sizeProp ?? "sm"
  const [overflowRef, overflowing] = useOverflowing<HTMLDivElement>()
  const mergedRef = useMergedRef(ref, overflowRef)
  return (
    <AlertDialogPrimitive.Portal>
      <AlertDialogPrimitive.Backdrop
        data-slot="alert-dialog-backdrop"
        className={dialogBackdropClass}
      />
      <AlertDialogPrimitive.Popup
        ref={mergedRef}
        data-slot="alert-dialog-content"
        data-size={size}
        data-overflowing={overflowing ? "" : undefined}
        className={dialogPopupClass(size, className)}
        {...props}
      >
        {children}
      </AlertDialogPrimitive.Popup>
    </AlertDialogPrimitive.Portal>
  )
}

function AlertDialogTitle({ className, ...props }: AlertDialogPrimitive.Title.Props) {
  return (
    <AlertDialogPrimitive.Title
      data-slot="alert-dialog-title"
      className={cn(dialogTitleClass, className)}
      {...props}
    />
  )
}

function AlertDialogDescription({
  className,
  ...props
}: AlertDialogPrimitive.Description.Props) {
  return (
    <AlertDialogPrimitive.Description
      data-slot="alert-dialog-description"
      className={cn(dialogDescriptionClass, className)}
      {...props}
    />
  )
}

function AlertDialogFooter({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div data-slot="alert-dialog-footer" className={cn(dialogFooterClass, className)} {...props} />
  )
}

function AlertDialogClose({ ...props }: AlertDialogPrimitive.Close.Props) {
  return <AlertDialogPrimitive.Close data-slot="alert-dialog-close" {...props} />
}

export {
  AlertDialog,
  AlertDialogTrigger,
  AlertDialogContent,
  AlertDialogTitle,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogClose,
}
