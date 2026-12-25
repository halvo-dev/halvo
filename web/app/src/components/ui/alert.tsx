import type * as React from "react"
import { cva, type VariantProps } from "class-variance-authority"
import { cn } from "@/lib/utils"

// The tinted surfaces of each variant, shared with the compact Callout
// (callout.tsx) so both read as the same family.
const alertToneVariants = cva("", {
  variants: {
    variant: {
      default: "bg-card text-card-foreground *:[svg]:text-muted-foreground",
      info: "border-info-solid/25 klarsicht:border-info-solid bg-info-soft text-foreground *:data-[slot=alert-description]:text-foreground *:[svg]:text-info",
      success:
        "border-success-solid/25 klarsicht:border-success-solid bg-success-soft text-foreground *:data-[slot=alert-description]:text-foreground *:[svg]:text-success",
      warning:
        "border-warning-solid/30 klarsicht:border-warning-solid bg-warning-soft text-foreground *:data-[slot=alert-description]:text-foreground *:[svg]:text-warning",
      destructive:
        "border-danger-solid/30 klarsicht:border-danger-line bg-danger-soft text-foreground *:data-[slot=alert-description]:text-foreground *:[svg]:text-destructive",
    },
  },
  defaultVariants: {
    variant: "default",
  },
})

function alertVariants(props?: VariantProps<typeof alertToneVariants>) {
  // Plain concatenation, as cva did: tailwind-merge must not reorder the tones.
  return [
    "group/alert relative grid w-full gap-1 rounded-xl border px-4 py-3 text-left text-sm has-data-[slot=alert-action]:relative has-data-[slot=alert-action]:pr-18 has-[>svg]:grid-cols-[auto_minmax(0,1fr)] has-[>svg]:gap-x-3 *:[svg]:row-span-2 *:[svg]:translate-y-0.5 *:[svg]:text-current *:[svg:not([class*='size-'])]:size-4",
    alertToneVariants(props),
  ].join(" ")
}

function Alert({
  className,
  variant,
  ...props
}: React.ComponentProps<"div"> & VariantProps<typeof alertToneVariants>) {
  return (
    <div
      data-slot="alert"
      role="alert"
      className={cn(alertVariants({ variant }), className)}
      {...props}
    />
  )
}

function AlertTitle({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="alert-title"
      className={cn(
        "font-semibold group-has-[>svg]/alert:col-start-2 [&_a]:underline [&_a]:underline-offset-3 [&_a]:hover:text-foreground",
        className
      )}
      {...props}
    />
  )
}

function AlertDescription({
  className,
  ...props
}: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="alert-description"
      className={cn(
        "text-sm text-balance text-muted-foreground md:text-pretty [&_a]:underline [&_a]:underline-offset-3 [&_a]:hover:text-foreground [&_p:not(:last-child)]:mb-4",
        // A long (German) button label wraps on phones instead of overflowing.
        "max-sm:[&_[data-slot=button]]:h-auto max-sm:[&_[data-slot=button]]:min-h-10 max-sm:[&_[data-slot=button]]:max-w-full max-sm:[&_[data-slot=button]]:shrink max-sm:[&_[data-slot=button]]:whitespace-normal",
        className
      )}
      {...props}
    />
  )
}

function AlertAction({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="alert-action"
      className={cn("absolute top-2 right-2", className)}
      {...props}
    />
  )
}

export { Alert, AlertTitle, AlertDescription, AlertAction, alertToneVariants }
