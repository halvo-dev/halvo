// Alpenglow: the count next to a panel or section title ("Servers 4"). A
// quiet framed number; what it counts is said by the title, or by `label`
// where the title alone does not name it.
import type { ReactNode } from "react";
import { cn } from "@/lib/utils";

export function CountBadge({
  children,
  label,
  className,
}: {
  /** The formatted number, e.g. `number(total)`. */
  children: ReactNode;
  /** The count in words for screen readers, e.g. t`4 servers`; replaces the bare number. */
  label?: string | undefined;
  className?: string;
}) {
  return (
    <span
      data-slot="count-badge"
      className={cn(
        "inline-flex shrink-0 items-center rounded-md border bg-secondary px-[7px] text-[13px] leading-[21px] font-medium tracking-normal text-muted-foreground tabular-nums",
        className,
      )}
    >
      {label === undefined ? (
        children
      ) : (
        <>
          <span aria-hidden="true">{children}</span>
          <span className="sr-only">{label}</span>
        </>
      )}
    </span>
  );
}
