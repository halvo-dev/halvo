import type * as React from "react"
import { cn } from "@/lib/utils"

function Label({ className, htmlFor, children, ...props }: React.ComponentProps<"label">) {
  // htmlFor and children are explicit so the association with a control is visible to lint
  // (a11y/noLabelWithoutControl); callers must pass it or nest the control.
  return (
    <label
      htmlFor={htmlFor}
      data-slot="label"
      className={cn(
        "flex items-center gap-2 text-sm leading-none font-medium select-none group-data-[disabled=true]:pointer-events-none group-data-[disabled=true]:opacity-50 peer-disabled:cursor-not-allowed peer-disabled:opacity-50",
        className
      )}
      {...props}
    >
      {children}
    </label>
  )
}

export { Label }
