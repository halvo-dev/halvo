import { Button as ButtonPrimitive } from "@base-ui/react/button"
import { cva, type VariantProps } from "class-variance-authority"
import { cn } from "@/lib/utils"

const buttonVariants = cva(
  "group/button relative inline-flex items-center justify-center rounded-md border border-transparent bg-clip-padding text-sm font-semibold transition-[color,background-color,border-color,box-shadow,opacity] select-none pointer-coarse:min-h-11 pointer-coarse:min-w-11 active:not-aria-[haspopup]:not-disabled:not-aria-disabled:translate-y-px disabled:not-aria-busy:cursor-not-allowed aria-disabled:not-aria-busy:cursor-not-allowed aria-busy:cursor-progress aria-invalid:border-destructive [&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-4",
  {
    variants: {
      variant: {
        // The one accent: the primary action of a view, lit like alpenglow
        // (a top highlight and a soft drop, mockup C).
        default:
          "action-button bg-primary text-primary-foreground shadow-primary hover:not-disabled:not-aria-disabled:bg-primary-hover aria-expanded:not-disabled:not-aria-disabled:bg-primary-hover",
        // A raised plate with a firm edge (mockup C `.btn-secondary`).
        outline:
          "border-border-strong bg-card text-foreground shadow-xs hover:not-disabled:not-aria-disabled:border-input hover:not-disabled:not-aria-disabled:bg-accent aria-expanded:bg-accent dark:bg-secondary",
        secondary:
          "bg-secondary text-secondary-foreground hover:not-disabled:not-aria-disabled:bg-accent aria-expanded:bg-accent",
        ghost:
          "text-foreground hover:not-disabled:not-aria-disabled:bg-accent aria-expanded:bg-accent",
        destructive:
          "action-button border-danger-line bg-danger-soft text-destructive hover:not-disabled:not-aria-disabled:border-destructive/60 hover:not-disabled:not-aria-disabled:bg-[color-mix(in_oklab,var(--danger-soft),var(--destructive)_10%)]",
        link: "text-primary underline-offset-4 hover:not-disabled:not-aria-disabled:underline",
      },
      size: {
        // Audit WEB-15: 40 px, the product's target size (was h-8 plus a
        // className="h-10" override at almost every call site).
        default:
          "h-10 shrink-0 gap-1.5 px-2.5 whitespace-nowrap has-data-[icon=inline-end]:pr-2 has-data-[icon=inline-start]:pl-2",
        // Long (German) labels wrap instead of overflowing; at least 40 px high.
        // Not shrink-0 (TASK-0298): in a flex row the button may get narrower
        // than its one-line label, so the label wraps instead of overflowing.
        wrap: "h-auto min-h-10 max-w-full min-w-0 gap-1.5 px-2.5 py-2 whitespace-normal has-data-[icon=inline-end]:pr-2 has-data-[icon=inline-start]:pl-2",
        xs: "h-6 shrink-0 gap-1 whitespace-nowrap rounded-[min(var(--radius-md),10px)] px-2 text-xs in-data-[slot=button-group]:rounded-lg has-data-[icon=inline-end]:pr-1.5 has-data-[icon=inline-start]:pl-1.5 [&_svg:not([class*='size-'])]:size-3",
        sm: "h-7 shrink-0 gap-1 whitespace-nowrap rounded-[min(var(--radius-md),12px)] px-2.5 text-[0.8rem] in-data-[slot=button-group]:rounded-lg has-data-[icon=inline-end]:pr-1.5 has-data-[icon=inline-start]:pl-1.5 [&_svg:not([class*='size-'])]:size-3.5",
        lg: "h-9 shrink-0 gap-1.5 px-2.5 whitespace-nowrap has-data-[icon=inline-end]:pr-2 has-data-[icon=inline-start]:pl-2",
        icon: "size-8 shrink-0 whitespace-nowrap",
        "icon-xs":
          "size-6 shrink-0 whitespace-nowrap rounded-[min(var(--radius-md),10px)] in-data-[slot=button-group]:rounded-lg [&_svg:not([class*='size-'])]:size-3",
        "icon-sm":
          "size-7 shrink-0 whitespace-nowrap rounded-[min(var(--radius-md),12px)] in-data-[slot=button-group]:rounded-lg",
        "icon-lg": "size-9 shrink-0 whitespace-nowrap",
      },
    },
    compoundVariants: [
      {
        variant: ["outline", "secondary", "ghost", "link"],
        className: "disabled:opacity-55 aria-disabled:opacity-55",
      },
    ],
    defaultVariants: {
      variant: "default",
      size: "default",
    },
  }
)

function Button({
  className,
  variant = "default",
  size = "default",
  ...props
}: ButtonPrimitive.Props & VariantProps<typeof buttonVariants>) {
  return (
    <ButtonPrimitive
      data-slot="button"
      className={cn(buttonVariants({ variant, size, className }))}
      {...props}
    />
  )
}

export { Button, buttonVariants }
