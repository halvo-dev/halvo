// TASK-0587 (F2-UI-03, Pelican's dashboard "grid"): the card view of
// `/servers`, chosen with the layout segments and stored as the account's
// `dashboard_layout`. A card is fed by the parts of a table row (AC-02), so
// neither view can drift: picture, name, facts and state, the address, CPU and
// memory as meters, disk and uptime as one line of text, the advisories, the
// quick actions and the row menu. Without live values the three limits stand in
// place of empty meters: the state pill says why, a screen reader hears it in
// words. The table stays the default.
//
// The whole card is the link to the server (the name link's ::after, like
// the table row); controls sit above it (z-10). Cards wrap their long German
// names and addresses and fall to one column on phones.
import { useLingui } from "@lingui/react/macro";
import type { ReactNode } from "react";
import { Skeleton } from "@/components/ui/skeleton";
import { UsageDash } from "@/components/ui/usage-meter";
import type { ServerRowParts } from "@/features/servers/server-list";
import { ServerFacts, ServerNameCell } from "@/features/servers/server-row-cells";
import { AdvisoryLine } from "@/features/servers/server-ui";
import type { Server } from "@/lib/api";
import { cn } from "@/lib/utils";

const gridClass =
  "grid grid-cols-[repeat(auto-fill,minmax(min(100%,19.5rem),1fr))] gap-5 max-sm:gap-4";
const cardClass =
  "relative flex min-w-0 flex-col gap-2.5 rounded-xl border bg-card px-[23px] pt-5 pb-3 transition-colors hover:border-border-strong max-sm:px-4 max-sm:pt-4 max-sm:pb-3 motion-reduce:transition-none";

/** Small enough for "Disk 18.6 GiB / 20 GiB · Uptime 32 days" on one line at 1440 px. */
const diskLineClass = "min-w-0 text-xs leading-5 break-words text-muted-foreground";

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
  limits,
  runtimeState,
  disk,
  uptime,
}: {
  parts: ServerRowParts;
  /** CPU and memory (`ServerUsageCell` with `label` and `wide`); undefined without values. */
  meters: ReactNode;
  /** The limits as text ("/ 8 GiB", "no limit"), named where no meter shows them. */
  limits: { cpu: string; memory: string; disk: string };
  /** Says why there are no values; only a running server without them is a gap to show. */
  runtimeState: Server["runtime_state"];
  /** The measured disk usage with its limit; undefined without a value. */
  disk: ReactNode | undefined;
  /** The uptime or "Running since just now"; undefined while the server does not run. */
  uptime: ReactNode;
}) {
  const { t } = useLingui();
  const facts =
    parts.software !== undefined || parts.node !== undefined || parts.access !== undefined;
  return (
    <li className={cardClass} data-slot="card" data-server-card={parts.id}>
      {parts.sweep}
      <div className="flex min-w-0 flex-wrap items-start gap-x-3 gap-y-2">
        <div className="min-w-0 flex-[1_1_11.5rem]">
          <ServerNameCell
            serverId={parts.id}
            name={parts.name}
            picture={parts.picture}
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
        {/* Top right; a long state in a narrow card stands below the name, or it
            would break the address into pieces. */}
        <div className="max-w-full shrink-0">{parts.state}</div>
      </div>
      <AdvisoryLine advisories={parts.advisories ?? []} />
      {meters !== undefined ? (
        <>
          <div className="grid min-w-0 grid-cols-2 gap-x-3">{meters}</div>
          <p className={diskLineClass}>
            <span data-usage="disk">
              {t`Disk`}{" "}
              {disk ?? (
                <>
                  <UsageDash label={t`No live values`} /> {limits.disk}
                </>
              )}
            </span>
            {uptime !== undefined && (
              <span data-card-uptime="">
                {" · "}
                {t`Uptime`} <span className="text-foreground">{uptime}</span>
              </span>
            )}
          </p>
        </>
      ) : (
        <CardLimits limits={limits} runtimeState={runtimeState} disk={disk} uptime={uptime} />
      )}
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

/**
 * A card without live values: its three limits, each where a running card has
 * the value. The state pill says why there are no values, so the reason is only
 * spoken; a running server should have values, so there it is shown.
 */
function CardLimits({
  limits,
  runtimeState,
  disk,
  uptime,
}: {
  limits: { cpu: string; memory: string; disk: string };
  runtimeState: Server["runtime_state"];
  disk: ReactNode | undefined;
  uptime: ReactNode;
}) {
  const { t } = useLingui();
  const reason =
    runtimeState === "offline"
      ? t`No live values while the server is not running.`
      : runtimeState === "stopping"
        ? t`No live values while the server is stopping.`
        : t`No live values from this server yet.`;
  const limitText = (limit: string) => {
    const value = limit.replace(/^\/ /u, "");
    // "no limit" stands as it is.
    return value === limit ? limit : t`max. ${value}`;
  };
  const running = runtimeState === "running";
  return (
    <div className="flex min-w-0 flex-col gap-2.5" data-card-no-values="">
      <p className={running ? diskLineClass : "sr-only"}>{reason}</p>
      <dl className="grid min-w-0 grid-cols-2 gap-x-3 gap-y-2.5 text-muted-foreground tabular-nums">
        {(
          [
            ["cpu", t`CPU`, limits.cpu],
            ["memory", t`Memory`, limits.memory],
          ] as const
        ).map(([metric, term, limit]) => (
          <div key={metric} className="min-w-0" data-usage={metric}>
            <dt className="text-xs leading-4">{term}</dt>
            <dd className="text-[13px] leading-5 break-words">{limitText(limit)}</dd>
          </div>
        ))}
        <div className={cn(diskLineClass, "col-span-full")} data-usage="disk">
          <dt className="inline">{t`Disk`}</dt>{" "}
          <dd className="inline">{disk ?? limitText(limits.disk)}</dd>
        </div>
      </dl>
      {uptime !== undefined && (
        <p className={diskLineClass} data-card-uptime="">
          {t`Uptime`} <span className="text-foreground">{uptime}</span>
        </p>
      )}
    </div>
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
      <div className="flex min-w-0 items-start gap-3">
        <Skeleton className="size-[38px] shrink-0 rounded-lg" />
        <div className="flex min-w-0 flex-1 flex-col">
          <Bar line="h-6" width={["w-28", "w-36", "w-24", "w-32"][index % 4] ?? "w-28"} />
          <Bar line="h-[1.125rem]" width="w-28" />
          <Bar line="h-6 pointer-coarse:h-7" width="w-32" />
        </div>
        <Skeleton className="h-7 w-20 rounded-full" />
      </div>
      <span className="grid grid-cols-2 gap-x-3">
        {["cpu", "memory"].map((key) => (
          <span key={key} className="flex flex-col">
            <Bar line="h-4" width="w-12" />
            <Bar line="h-5" width="w-20" />
            <Skeleton className="mt-1 h-[5px] w-full" />
          </span>
        ))}
      </span>
      <Bar line="h-5" width="w-48" />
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
