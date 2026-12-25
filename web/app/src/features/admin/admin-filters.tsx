// Alpenglow (docs/design/patterns.md "Filters and search"): the one filter bar
// of the admin lists. The text search comes first, the other filters stand
// beside it with their labels above, all controls on one line; under it the
// result line and, while a filter is set, "Reset filters". The bar decides
// only where things stand: what a filter does, and when, is the page's.
import { Trans } from "@lingui/react/macro";
import { XIcon } from "lucide-react";
import { type ComponentProps, type ReactNode, useId, useRef } from "react";
import { Button } from "@/components/ui/button";
import { selectClass } from "@/components/ui/control";
import { Label } from "@/components/ui/label";
import { cn } from "@/lib/utils";

/** The width of the search field in a `FilterBar`: the field and its button on one line. */
export const filterSearchClass = "w-full sm:w-auto sm:min-w-80 sm:flex-[1_1_20rem] sm:max-w-lg";

export function FilterBar({
  label,
  children,
  status,
  onReset,
  aside,
  className,
  ...props
}: {
  /** Names the search landmark, e.g. t`Filter users`. */
  label: string;
  /** The controls, the text search first. */
  children: ReactNode;
  /** The result line ("12 users shown."); always mounted, so a change is announced. */
  status?: ReactNode;
  /** Clears every filter; leave it out while none is set. */
  onReset?: (() => void) | undefined;
  /** Facts or actions of the shown data at the end of the result line. */
  aside?: ReactNode;
  className?: string;
} & Record<`data-${string}`, string>) {
  const bar = useRef<HTMLElement>(null);
  return (
    <div className="flex min-w-0 flex-col gap-3" {...props}>
      <search
        ref={bar}
        aria-label={label}
        className={cn("flex min-w-0 flex-wrap items-start gap-3", className)}
      >
        {children}
      </search>
      {(status !== undefined || onReset !== undefined || aside !== undefined) && (
        <div className="flex min-h-7 min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
          {status !== undefined && (
            <p role="status" className="min-w-0 text-sm break-words text-muted-foreground">
              {status}
            </p>
          )}
          {onReset !== undefined && (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="pointer-coarse:min-h-11"
              onClick={() => {
                onReset();
                // The button goes away with the filters: keep the focus in the bar.
                bar.current?.querySelector<HTMLElement>("input, select, button")?.focus();
              }}
            >
              <XIcon aria-hidden="true" />
              <Trans>Reset filters</Trans>
            </Button>
          )}
          {aside !== undefined && (
            <div className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2 sm:ml-auto">
              {aside}
            </div>
          )}
        </div>
      )}
    </div>
  );
}

/** One control of a filter bar with its label above it. */
export function FilterField({
  label,
  htmlFor,
  children,
  className,
}: {
  label: ReactNode;
  /** The control's id; leave it out for a group that names itself (chips). */
  htmlFor?: string;
  children: ReactNode;
  className?: string;
}) {
  return (
    <div
      className={cn(
        "flex min-w-0 flex-[1_1_calc(50%-0.75rem)] flex-col gap-1.5 sm:w-44 sm:flex-none",
        className,
      )}
    >
      {htmlFor !== undefined ? (
        <Label htmlFor={htmlFor}>{label}</Label>
      ) : (
        // The group inside has the same name for assistive technology.
        <span aria-hidden="true" className="text-sm leading-none font-medium">
          {label}
        </span>
      )}
      {children}
    </div>
  );
}

/** A native select as a filter; it applies at once. */
export function FilterSelect({
  label,
  className,
  id: idProp,
  ...props
}: { label: ReactNode } & ComponentProps<"select">) {
  const ownId = useId();
  const id = idProp ?? ownId;
  return (
    <FilterField label={label} htmlFor={id} {...(className !== undefined ? { className } : {})}>
      <select id={id} className={selectClass} {...props} />
    </FilterField>
  );
}
