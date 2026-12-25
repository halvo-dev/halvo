import type { ComponentProps } from "react";
import { cn } from "@/lib/utils";

/** A key cap: the UI face on the card surface with a hairline. */
export function Kbd({ className, ...props }: ComponentProps<"kbd">) {
  return (
    <kbd
      className={cn(
        "inline-grid h-5.5 min-w-5.5 place-items-center rounded-sm border bg-card px-1.5 font-sans text-xs leading-none font-medium tracking-[0.02em] whitespace-nowrap text-muted-foreground",
        className,
      )}
      {...props}
    />
  );
}
