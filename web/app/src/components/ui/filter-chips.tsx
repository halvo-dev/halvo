// Filter chips (TASK-0290, shared since TASK-0312, rule 11): one compact row of toggle buttons
// (`aria-pressed`) instead of a block of labelled filter groups. A group is a
// fieldset with a visually hidden legend, so a screen reader still hears what
// the chips filter; the chips of a group sit in one wrapping row.
import { CheckIcon } from "lucide-react";
import type { ReactNode } from "react";
import { cn } from "@/lib/utils";

const chipClass =
  "inline-flex min-h-8 items-center gap-1.5 rounded-full border border-border bg-card px-3 py-1 text-sm text-muted-foreground transition-colors hover:border-border-strong hover:text-foreground focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring pointer-coarse:min-h-11 aria-pressed:border-primary aria-pressed:bg-info-soft aria-pressed:font-medium aria-pressed:text-foreground motion-reduce:transition-none";

export function FilterChip({
  pressed,
  onClick,
  children,
  count,
}: {
  pressed: boolean;
  onClick: () => void;
  children: ReactNode;
  /** A muted count after the label, e.g. how many loaded items match. */
  count?: string;
}) {
  return (
    <button type="button" aria-pressed={pressed} onClick={onClick} className={chipClass}>
      {pressed && <CheckIcon aria-hidden="true" className="size-3.5 shrink-0" />}
      {children}
      {count !== undefined && " "}
      {count !== undefined && (
        <span className="text-xs text-muted-foreground tabular-nums">{count}</span>
      )}
    </button>
  );
}

/** One group of chips; `label` names it for assistive technology only. */
export function FilterChipGroup({
  label,
  children,
  className,
}: {
  label: string;
  children: ReactNode;
  className?: string;
}) {
  return (
    <fieldset className={cn("flex min-w-0 flex-wrap items-center gap-1.5", className)}>
      <legend className="sr-only">{label}</legend>
      {children}
    </fieldset>
  );
}
