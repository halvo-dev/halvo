// TASK-0587 (F2-UI-03, Pelican's dashboard "grid"): the card view of
// `/servers`, chosen with the layout segments and stored as the account's
// `dashboard_layout`. A card is fed by the parts of a table row (AC-02), so
// neither view can drift: picture, name, facts and state, the address, CPU,
// memory and disk against the limits, the uptime, the advisories, the quick
// actions and the row menu. The table stays the default.
//
// The whole card is the link to the server (the name link's ::after, like
// the table row); controls sit above it (z-10). Cards wrap their long German
// names and addresses and fall to one column on phones.
import { useLingui } from "@lingui/react/macro";
import type { ReactNode } from "react";
import { Skeleton } from "@/components/ui/skeleton";
import type { ServerRowParts } from "@/features/servers/server-list";
import { ServerFacts, ServerNameCell } from "@/features/servers/server-row-cells";
import { AdvisoryLine } from "@/features/servers/server-ui";
import { cn } from "@/lib/utils";

const gridClass = "grid grid-cols-[repeat(auto-fill,minmax(min(100%,19.5rem),1fr))] gap-4";
const cardClass =
  "relative flex min-w-0 flex-col gap-4 rounded-xl border bg-card px-[23px] pt-5 pb-4 transition-colors hover:border-border-strong max-sm:px-4 max-sm:pt-4 max-sm:pb-3 motion-reduce:transition-none";

/** The cards of the list, one `<li>` each, named like the table ("Servers"). */
export function ServerCardGrid({
  children,
  loading,
}: {
  children: ReactNode;
  /** The loading grid (placeholder cards, hidden from assistive technology). */
  loading?: boolean;
}) {
  const { t } = useLingui();
  const pending = loading === true;
  return (
    <ul
      aria-label={pending ? undefined : t`Servers`}
      aria-hidden={pending || undefined}
      className={gridClass}
      data-server-cards={pending ? "skeleton" : ""}
    >
      {children}
    </ul>
  );
}

export function ServerCard({
  parts,
  meters,
  uptime,
}: {
  parts: ServerRowParts;
  /** The usage values with their names (`ServerUsageCell` with `label` and `wide`). */
  meters: ReactNode;
  /** The uptime, a dash, or "Running since just now". */
  uptime: ReactNode;
}) {
  const { t } = useLingui();
  const facts =
    parts.software !== undefined || parts.node !== undefined || parts.access !== undefined;
  return (
    <li className={cardClass} data-slot="card" data-server-card={parts.id}>
      {parts.sweep}
      <div className="flex min-w-0 items-start justify-between gap-3">
        <div className="min-w-0 flex-1">
          <ServerNameCell
            serverId={parts.id}
            name={parts.name}
            secondary={
              facts ? (
                <ServerFacts software={parts.software} node={parts.node} access={parts.access} />
              ) : undefined
            }
          >
            <span className="block max-w-full" data-card-address="">
              {parts.address}
            </span>
          </ServerNameCell>
        </div>
        <div className="max-w-[45%] shrink-0">{parts.state}</div>
      </div>
      <AdvisoryLine advisories={parts.advisories ?? []} />
      <div className="grid min-w-0 grid-cols-2 gap-x-3 gap-y-3">
        {meters}
        <span className="flex min-w-0 flex-col items-start text-sm" data-card-uptime="">
          <span className="text-xs leading-4 text-muted-foreground">{t`Uptime`}</span>
          <span className="max-w-full leading-5 break-words">{uptime}</span>
        </span>
      </div>
      <div className="mt-auto flex min-w-0 flex-col gap-1">
        {parts.status}
        <div className="flex min-w-0 items-center justify-between gap-2">
          <div className="relative z-10 min-w-0" data-quick-actions-place="card">
            {parts.quickActions}
          </div>
          <div className="relative z-10 -mr-2 shrink-0">{parts.menu}</div>
        </div>
      </div>
    </li>
  );
}

function Bar({ line, width }: { line: string; width: string }) {
  return (
    <span className={cn("flex items-center", line)}>
      <Skeleton className={cn("h-3 max-w-full", width)} />
    </span>
  );
}

/** One loading card: the same blocks with placeholder lines of the same heights. */
function ServerCardSkeleton({ index }: { index: number }) {
  return (
    <li className={cardClass} data-slot="card" data-skeleton-card="">
      <div className="flex min-w-0 items-start justify-between gap-3">
        <div className="flex min-w-0 flex-1 items-start gap-3">
          <Skeleton className="size-[38px] shrink-0 rounded-lg" />
          <div className="flex min-w-0 flex-1 flex-col">
            <Bar line="h-5" width={["w-40", "w-52", "w-32", "w-44"][index % 4] ?? "w-40"} />
            <Bar line="h-[1.125rem]" width="w-28" />
            <Bar line="h-6 pointer-coarse:h-11" width="w-32" />
          </div>
        </div>
        <Skeleton className="h-7 w-20 rounded-full" />
      </div>
      <span className="grid grid-cols-2 gap-x-3 gap-y-3">
        {["cpu", "memory", "disk", "uptime"].map((key) => (
          <span key={key} className="flex flex-col">
            <Bar line="h-4" width="w-12" />
            <Bar line="h-5" width="w-20" />
            {key !== "uptime" && <Skeleton className="mt-1 h-[5px] w-full" />}
          </span>
        ))}
      </span>
      <span className="mt-auto flex h-[34px] items-center pointer-coarse:h-11">
        <Skeleton className="h-4 w-28" />
      </span>
    </li>
  );
}

/** The loading cards in the grid of the loaded view. */
export function ServerCardGridSkeleton({ rows }: { rows: number }) {
  return (
    <ServerCardGrid loading>
      {Array.from({ length: rows }, (_, index) => `card-${index}`).map((key, index) => (
        <ServerCardSkeleton key={key} index={index} />
      ))}
    </ServerCardGrid>
  );
}
