import { CircleAlertIcon, CircleCheckIcon } from "lucide-react";
import { type ReactNode, useEffect, useRef } from "react";
import { headingFocusClass } from "@/lib/focus";
import { cn } from "@/lib/utils";

/**
 * The end state of a link flow (done, or an invalid link). Its heading takes
 * focus when it appears, so keyboard and screen-reader users land on the
 * result instead of on the removed form.
 */
export function AuthOutcome({
  tone,
  title,
  children,
  focus = true,
}: {
  tone: "success" | "problem";
  title: string;
  children: ReactNode;
  /** False when the outcome is the first thing on the page (the `<h1>` gets focus then). */
  focus?: boolean;
}) {
  const headingRef = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    if (focus) headingRef.current?.focus();
  }, [focus]);
  const Icon = tone === "success" ? CircleCheckIcon : CircleAlertIcon;
  return (
    <div
      role={tone === "success" ? "status" : "alert"}
      className="flex flex-col gap-2"
      data-outcome={tone}
    >
      <h2
        ref={headingRef}
        tabIndex={-1}
        className={cn(
          "flex items-start gap-2 font-medium",
          tone === "problem" && "text-destructive",
          headingFocusClass,
        )}
      >
        <Icon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
        <span className="min-w-0 break-words">{title}</span>
      </h2>
      <div className="flex flex-col gap-2 text-sm text-muted-foreground">{children}</div>
    </div>
  );
}
