"use client"

import { Popover as PopoverPrimitive } from "@base-ui/react/popover"
import { useLingui } from "@lingui/react/macro"
import { InfoIcon } from "lucide-react"
import type * as React from "react"
import { usePortalContainer } from "@/components/layout/portal-container"
import { cn } from "@/lib/utils"
import { buttonVariants } from "./button"

/**
 * Longer help behind a small info button (density rule 2 and 5: a page
 * description stays one line, the rest lives here). A Base UI Popover: the
 * button names what it explains (`label`), Escape and a click outside close
 * it, focus returns to the button. Portaled with the menus, inside a landmark.
 */
function InfoPopover({
  label,
  children,
  className,
}: {
  /** Accessible name of the button, e.g. "About backups". */
  label?: string | undefined
  children: React.ReactNode
  className?: string
}) {
  const { t } = useLingui()
  const container = usePortalContainer()
  return (
    <PopoverPrimitive.Root>
      <PopoverPrimitive.Trigger
        data-slot="info-popover-trigger"
        aria-label={label ?? t`More information`}
        className={cn(
          buttonVariants({ variant: "ghost", size: "icon" }),
          "size-7 text-muted-foreground pointer-coarse:size-11",
          className
        )}
      >
        <InfoIcon aria-hidden="true" className="size-4" />
      </PopoverPrimitive.Trigger>
      <PopoverPrimitive.Portal container={container}>
        <PopoverPrimitive.Positioner side="bottom" align="start" sideOffset={6} className="z-50">
          <PopoverPrimitive.Popup
            data-slot="info-popover-content"
            className="max-w-[min(24rem,calc(100vw-2rem))] origin-(--transform-origin) rounded-xl border border-border-strong bg-popover p-4 text-sm text-popover-foreground shadow-md outline-none data-open:animate-in data-open:fade-in-0 data-open:zoom-in-95 data-closed:animate-out data-closed:fade-out-0 data-closed:zoom-out-95 motion-reduce:animate-none"
          >
            {children}
          </PopoverPrimitive.Popup>
        </PopoverPrimitive.Positioner>
      </PopoverPrimitive.Portal>
    </PopoverPrimitive.Root>
  )
}

export { InfoPopover }
