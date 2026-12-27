import { Button as ButtonPrimitive } from "@base-ui/react/button"
import { cva, type VariantProps } from "class-variance-authority"
import { cn } from "@/lib/utils"

// On the light page the soft surface alone is too close to the ground, so the
// edge is the stronger one there.
const softButton =
  "border-border bg-secondary text-secondary-foreground not-dark:border-border-strong klarsicht:border-border-strong hover:not-disabled:not-aria-disabled:border-border-strong hover:not-disabled:not-aria-disabled:bg-accent aria-expanded:border-border-strong aria-expanded:bg-accent"

// `labelled-button`: a size with a text label, so the button style "Icon only"
// (TASK-0600, styles.css) may hide it beside an icon. `keeps-label`: never
// here; on a wrapper it protects every button inside.
const buttonVariants = cva(
  "group/button relative inline-flex items-center justify-center rounded-md border border-transparent text-sm font-[530] transition-[color,background-color,border-color,box-shadow,opacity] select-none pointer-coarse:min-h-11 pointer-coarse:min-w-11 active:not-aria-[haspopup]:not-disabled:not-aria-disabled:translate-y-px disabled:not-aria-busy:cursor-not-allowed aria-disabled:not-aria-busy:cursor-not-allowed aria-busy:cursor-progress aria-invalid:border-destructive [&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-4",
  {
    variants: {
      variant: {
        // The primary action of a view: apricot with dark text in both themes
        // (--cta). The accent for text, links and selection is --primary.
        default:
          "action-button border-cta-border bg-cta font-[620] text-cta-foreground forced-colors:text-[ButtonText] hover:not-disabled:not-aria-disabled:bg-cta-hover aria-expanded:not-disabled:not-aria-disabled:bg-cta-hover",
        // Every other action: the soft surface with an edge, one step up on
        // hover. `secondary` is the same button under its shadcn name.
        outline: softButton,
        secondary: softButton,
        ghost:
          "text-foreground hover:not-disabled:not-aria-disabled:bg-accent aria-expanded:bg-accent",
        // A destructive action on a page: the soft button with danger text. It
        // opens a confirmation, whose button is `destructive-solid`.
        destructive:
          "keeps-label action-button border-border bg-secondary text-destructive not-dark:border-border-strong klarsicht:border-border-strong hover:not-disabled:not-aria-disabled:bg-accent aria-expanded:not-disabled:not-aria-disabled:bg-accent",
        // The last step of a confirmation, never a button on a page.
        "destructive-solid":
          "keeps-label action-button bg-destructive font-[620] text-destructive-foreground hover:not-disabled:not-aria-disabled:bg-[color-mix(in_oklab,var(--destructive),var(--foreground)_14%)]",
        link: "text-primary underline-offset-4 hover:not-disabled:not-aria-disabled:underline",
      },
      size: {
        // Audit WEB-15: 40 px, the product's target size (was h-8 plus a
        // className="h-10" override at almost every call site).
        default:
          "labelled-button h-10 shrink-0 gap-2 px-3.5 whitespace-nowrap has-data-[icon=inline-end]:pe-3 has-data-[icon=inline-start]:ps-3",
        // Long (German) labels wrap instead of overflowing; at least 40 px high.
        // Not shrink-0 (TASK-0298): in a flex row the button may get narrower
        // than its one-line label, so the label wraps instead of overflowing.
        wrap: "labelled-button h-auto min-h-10 max-w-full min-w-0 gap-2 px-3.5 py-2 whitespace-normal has-data-[icon=inline-end]:pe-3 has-data-[icon=inline-start]:ps-3",
        xs: "labelled-button h-6 shrink-0 gap-1 whitespace-nowrap rounded-sm px-2 text-xs has-data-[icon=inline-end]:pe-1.5 has-data-[icon=inline-start]:ps-1.5 [&_svg:not([class*='size-'])]:size-3",
        sm: "labelled-button h-7 shrink-0 gap-1 whitespace-nowrap px-2.5 text-[13px] has-data-[icon=inline-end]:pe-1.5 has-data-[icon=inline-start]:ps-1.5 [&_svg:not([class*='size-'])]:size-3.5",
        lg: "labelled-button h-9 shrink-0 gap-2 px-3 whitespace-nowrap has-data-[icon=inline-end]:pe-2.5 has-data-[icon=inline-start]:ps-2.5",
        icon: "size-[34px] shrink-0 whitespace-nowrap",
        "icon-xs":
          "size-6 shrink-0 whitespace-nowrap rounded-sm [&_svg:not([class*='size-'])]:size-3",
        "icon-sm": "size-7 shrink-0 whitespace-nowrap",
        "icon-lg": "size-9 shrink-0 whitespace-nowrap",
      },
    },
    compoundVariants: [
      // An icon on its own is quiet until it is pointed at.
      {
        variant: "ghost",
        size: ["icon", "icon-xs", "icon-sm", "icon-lg"],
        className:
          "text-muted-foreground hover:not-disabled:not-aria-disabled:text-foreground aria-expanded:text-foreground",
      },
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
