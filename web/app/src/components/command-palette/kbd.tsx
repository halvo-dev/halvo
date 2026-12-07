import type { ComponentProps } from "react";
import { cn } from "@/lib/utils";

/** A key cap (TASK-0443 mockup): mono, a firmer bottom edge, on the card surface. */
export function Kbd({ className, ...props }: ComponentProps<"kbd">) {
  return (
    <kbd
      className={cn(
        "inline-grid h-[22px] min-w-[22px] place-items-center rounded-[5px] border border-b-2 border-border-strong bg-card px-[5px] font-mono text-[0.71875rem] leading-none font-medium text-muted-foreground",
        className,
      )}
      {...props}
    />
  );
}
