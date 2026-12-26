// What a node in the list needs, as one line of its row (TASK-0640 Q2): the
// reason is always visible, the steps open below it. The list stays compact
// with one node offline as with ten; the node page tells the same in a Callout.
import { ChevronRightIcon } from "lucide-react";
import type { ReactNode } from "react";
import { cn } from "@/lib/utils";

const TONES = {
  danger: "text-destructive",
  warning: "text-warning",
  neutral: "text-muted-foreground",
} as const;

export function NodeAttentionLine({
  tone,
  icon,
  reason,
  label,
  children,
  ...props
}: {
  tone: keyof typeof TONES;
  icon: ReactNode;
  /** What is wrong and since when. */
  reason: ReactNode;
  /** Names the disclosure, e.g. "How to fix this". */
  label: ReactNode;
  /** The steps. */
  children: ReactNode;
} & Record<`data-${string}`, string | undefined>) {
  return (
    <details className="group/attention min-w-0 text-sm" {...props}>
      <summary className="flex min-h-6 min-w-0 cursor-pointer list-none items-start gap-2 rounded-sm focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring focus-visible:outline-solid pointer-coarse:min-h-11 pointer-coarse:py-2 [&::-webkit-details-marker]:hidden">
        <span aria-hidden="true" className={cn("mt-0.5 shrink-0 [&_svg]:size-4", TONES[tone])}>
          {icon}
        </span>
        <span className="flex min-w-0 flex-wrap items-baseline gap-x-4 gap-y-1">
          <span className="min-w-0 break-words">{reason}</span>{" "}
          <span className="inline-flex items-center gap-1 font-medium underline-offset-3 group-hover/attention:underline">
            {label}
            <ChevronRightIcon
              aria-hidden="true"
              className="size-4 shrink-0 transition-transform duration-200 group-open/attention:rotate-90 motion-reduce:transition-none"
            />
          </span>
        </span>
      </summary>
      <div className="flex min-w-0 flex-col items-start gap-2.5 pt-2 pb-1 pl-6">{children}</div>
    </details>
  );
}
