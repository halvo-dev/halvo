// TASK-0587 (F2-UI-03, Pelican's dashboard "grid"): the card view of
// `/servers`, chosen with the layout toggle and stored as the account's
// `dashboard_layout`. A card shows the facts of a table row (AC-02): state,
// glyph, name, egg · node · access, address with its copy button, the
// advisories, CPU, memory and disk against the limits, the uptime, the quick
// actions and the row menu. The table stays the default (patterns.md "Server
// table"); the cards use the same parts, so neither view can drift.
//
// The whole card is the link to the server (the name link's ::after, like
// the table row); controls sit above it (z-10). Cards wrap their long German
// names and addresses and fall to one column at 320 px; the usage values stack
// in narrow cards (container query) instead of squeezing.
import { useLingui } from "@lingui/react/macro";
import { Link } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { CategoryGlyph } from "@/components/category-glyph";
import { CopyButton } from "@/components/ui/copy-button";
import { Skeleton } from "@/components/ui/skeleton";
import type { ServerRowParts } from "@/features/servers/server-list";
import { AdvisoryLine } from "@/features/servers/server-ui";
import { cn } from "@/lib/utils";

const gridClass = "card-row grid grid-cols-1 gap-3 md:grid-cols-2 2xl:grid-cols-3";
const cardClass =
  "@container relative flex min-w-0 flex-col gap-3 rounded-xl border bg-card p-4 shadow-sm";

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

/** One usage value of a card: its label, the value against the limit, a thin bar. */
export interface CardMeter {
  key: string;
  label: string;
  /** `UsageText` (or the dash without live values). */
  value: ReactNode;
  /** The meter bar. */
  bar: ReactNode;
}

export function ServerCard({
  parts,
  meters,
  uptime,
}: {
  parts: ServerRowParts;
  meters: readonly CardMeter[];
  /** The uptime line (or "Running since just now"); nothing when the server is down. */
  uptime?: ReactNode;
}) {
  const { t } = useLingui();
  const name = parts.name;
  return (
    <li className={cardClass} data-slot="card" data-server-card={parts.id}>
      {parts.sweep}
      <div className="flex min-w-0 items-start gap-2">
        <div className="flex min-w-0 flex-1 flex-col gap-2">
          <span className="flex min-h-5 items-center">{parts.state}</span>
          <div className="flex min-w-0 items-start gap-2.5">
            {parts.glyph !== undefined && (
              <CategoryGlyph
                kind={parts.glyph}
                className="mt-0.5 size-[1.125rem] shrink-0 text-muted-foreground"
              />
            )}
            <div className="flex min-w-0 flex-1 flex-col gap-0.5">
              <Link
                to="/servers/$serverId"
                params={{ serverId: parts.id }}
                className="min-w-0 rounded-sm font-semibold break-words text-foreground after:absolute after:inset-0 after:rounded-xl after:content-[''] hover:underline hover:underline-offset-4"
              >
                {name}
              </Link>
              {(parts.meta.length > 0 || parts.access !== undefined) && (
                <span className="text-xs break-words text-muted-foreground" data-row-meta="">
                  {parts.meta.join(" · ")}
                  {parts.access !== undefined && (
                    <>
                      {parts.meta.length > 0 && " · "}
                      <span data-row-access={parts.access.kind}>{parts.access.text}</span>
                    </>
                  )}
                </span>
              )}
            </div>
          </div>
        </div>
        <div className="relative z-10 -mt-1 -mr-2 shrink-0">{parts.menu}</div>
      </div>
      {parts.address !== undefined ? (
        <span className="flex min-h-5 min-w-0 items-center gap-1" data-card-address="">
          <span translate="no" className="min-w-0 font-mono text-[0.8125rem] break-all">
            {parts.address}
          </span>
          <span className="relative z-10 -my-1.5 shrink-0">
            <CopyButton value={parts.address} label={t`Copy the address of ${name}`} iconOnly />
          </span>
        </span>
      ) : (
        <span className="min-h-5 text-sm text-faint-foreground" data-card-address="">
          <span aria-hidden="true">—</span>
          <span className="sr-only">{t`No address`}</span>
        </span>
      )}
      <AdvisoryLine advisories={parts.advisories ?? []} />
      <dl className="grid min-w-0 grid-cols-1 gap-2 @sm:grid-cols-3 @sm:gap-3">
        {meters.map((meter) => (
          <div
            key={meter.key}
            className="flex min-w-0 items-center gap-2 text-xs @sm:flex-col @sm:items-start @sm:gap-1"
            data-usage={meter.key}
          >
            <dt className="w-16 shrink-0 text-muted-foreground @sm:w-auto">{meter.label}</dt>
            <dd className="flex min-w-0 flex-1 items-center gap-2 @sm:w-full @sm:flex-col @sm:items-start @sm:gap-1.5">
              <span className="tabular-nums">{meter.value}</span>
              {meter.bar}
            </dd>
          </div>
        ))}
      </dl>
      {uptime !== undefined && (
        <span className="flex min-h-4 flex-col text-xs text-muted-foreground">{uptime}</span>
      )}
      {(parts.quickActions !== undefined || parts.status !== undefined) && (
        <div className="mt-auto flex min-w-0 flex-col gap-1">
          {parts.quickActions !== undefined && (
            <div className="relative z-10 self-start" data-quick-actions-place="card">
              {parts.quickActions}
            </div>
          )}
          {parts.status}
        </div>
      )}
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
      <div className="flex min-w-0 items-start gap-2">
        <div className="flex min-w-0 flex-1 flex-col gap-2">
          <Bar line="h-5" width="w-16" />
          <div className="flex min-w-0 items-start gap-2.5">
            <span className="mt-0.5 size-[1.125rem] shrink-0" />
            <div className="flex min-w-0 flex-1 flex-col gap-0.5">
              <Bar line="h-6" width={["w-40", "w-52", "w-32", "w-44"][index % 4] ?? "w-40"} />
              <Bar line="h-4" width="w-28" />
            </div>
          </div>
        </div>
        <span className="flex size-10 shrink-0 items-center justify-center">
          <Skeleton className="h-4 w-1.5" />
        </span>
      </div>
      <Bar line="h-5" width="w-36" />
      <span className="grid grid-cols-1 gap-2 @sm:grid-cols-3 @sm:gap-3">
        {["cpu", "memory", "disk"].map((key) => (
          <Bar key={key} line="h-4 @sm:h-10" width="w-24" />
        ))}
      </span>
      <span className="mt-auto flex h-10 items-center">
        <Skeleton className="h-6 w-28" />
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
