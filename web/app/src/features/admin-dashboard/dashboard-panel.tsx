import { Link } from "@tanstack/react-router";
import { type ReactNode, useId } from "react";
import { Card, CardContent, CardHeader } from "@/components/ui/card";
import { CountBadge } from "@/components/ui/count-badge";
import { cn } from "@/lib/utils";

export function DashboardPanel({
  title,
  count,
  note,
  facts,
  action,
  children,
  className,
  flush,
  fill,
}: {
  title: ReactNode;
  /** The number beside the title; not part of the region's name. */
  count?: string | undefined;
  /** A muted line under the title. */
  note?: ReactNode;
  /** Beside the title, on a line of its own on a phone. */
  facts?: ReactNode;
  action?: ReactNode;
  children: ReactNode;
  className?: string | undefined;
  flush?: boolean;
  /** The content may take the height of a taller neighbour (a flex column). */
  fill?: boolean;
}) {
  const heading = useId();
  return (
    <Card
      role="region"
      aria-labelledby={heading}
      className={cn("min-w-0 gap-3", flush && "gap-0 pb-0", className)}
    >
      <CardHeader
        className={cn(
          "flex min-w-0 flex-wrap items-center justify-between gap-x-3 gap-y-1",
          flush && "border-b pb-3.5",
        )}
      >
        <div className="min-w-0">
          <div className="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1">
            <h2 id={heading} className="text-section min-w-0 break-words">
              {title}
            </h2>
            {count !== undefined && <CountBadge>{count}</CountBadge>}
          </div>
          {note !== undefined && (
            <p className="text-[13px] leading-[1.125rem] break-words text-muted-foreground">
              {note}
            </p>
          )}
        </div>
        {facts !== undefined && (
          <div className="min-w-0 max-sm:order-last max-sm:basis-full sm:flex-1">{facts}</div>
        )}
        {action}
      </CardHeader>
      <CardContent className={cn("min-w-0", flush && "px-0", fill && "flex flex-1 flex-col")}>
        {children}
      </CardContent>
    </Card>
  );
}

export function WidgetLink({
  to,
  label,
  children,
}: {
  to:
    | "/admin/activity"
    | "/admin/health"
    | "/admin/nodes"
    | "/admin/servers"
    | "/admin/users"
    | "/servers";
  /** The whole name, starting with the visible words (WCAG 2.5.3 Label in Name). */
  label?: string;
  children: ReactNode;
}) {
  return (
    <Link
      to={to}
      aria-label={label}
      className="inline-flex min-h-6 items-center rounded-sm text-sm font-medium text-primary hover:underline hover:underline-offset-4 pointer-coarse:-my-2.5 pointer-coarse:min-h-11"
    >
      {children}
    </Link>
  );
}
