import { useLingui } from "@lingui/react/macro";
import { useSyncExternalStore } from "react";
import { Skeleton } from "@/components/ui/skeleton";
import { UsageBar } from "@/components/ui/usage-meter";
import { share } from "@/features/resources/resource-model";
import type { ServerSummary, ServerTone } from "@/features/servers/server-overview-model";
import { StateCounts } from "@/features/servers/server-state-counts";
import { formatBytes, getUnitSystem, subscribeUnitSystem } from "@/lib/format";
import { cn } from "@/lib/utils";

// TASK-0278 AC-01: a quiet strip below the list with the key numbers of the
// listed servers. Only the list's own data; a value the list cannot know is a
// dash, never a zero.
//
// TASK-0432 AC-04: every state the list knows has a fixed place in a fixed
// order (a zero is muted, it does not disappear), so the strip never changes
// shape; numbers, not sentences (`StateCounts`). A state the list does not
// carry (the admin list has no install state) has no place at all. "State
// unknown" is rare and shows only when a server is in it. Memory and disk show "in use / limit" only where the viewer
// sets those limits (owner or admin of every listed server); a subuser sees
// the state counts only.

/** The fixed order of the state columns (DESIGN.md "Status"). */
export const SUMMARY_TONES: readonly ServerTone[] = [
  "running",
  "starting",
  "installing",
  "error",
  "offline",
];

/** Servers per state; a state the list cannot know stays out. */
export type StripCounts = Partial<ServerSummary["counts"]> & { unknown?: number | undefined };

const NO_COUNTS: StripCounts = {
  running: 0,
  starting: 0,
  installing: 0,
  error: 0,
  offline: 0,
};

export function ServerSummaryStrip({
  counts: countsProp,
  memory,
  disk,
  loading,
  loadingUsage,
  loadingUnknown,
}: {
  counts?: StripCounts | undefined;
  /** Left out where the viewer does not set limits (subusers, the admin list). */
  memory?: ServerSummary["memory"] | undefined;
  disk?: ServerSummary["disk"] | undefined;
  /**
   * The list is loading: the same frame and columns with placeholders, the
   * usage part included, so the loaded strip takes exactly its place.
   */
  loading?: boolean;
  /** While loading: draw the usage part (the viewer's remembered variant). */
  loadingUsage?: boolean;
  /** While loading: draw the place "State unknown", which the loaded strip had last time. */
  loadingUnknown?: boolean | undefined;
}) {
  const counts = countsProp ?? NO_COUNTS;
  const pending = loading === true;
  const { t, i18n } = useLingui();
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const bytes = (value: number) => formatBytes(value, i18n.locale, units);
  const label: Record<ServerTone | "unknown", string> = {
    running: t`Running`,
    starting: t`Starting or stopping`,
    installing: t`Installing`,
    error: t`Failed`,
    offline: t`Offline`,
    unknown: t`State unknown`,
  };
  const places = [...SUMMARY_TONES, "unknown" as const].flatMap((key) => {
    const value = counts[key];
    if (key === "unknown" && pending) return loadingUnknown === true ? [{ key, value: 0 }] : [];
    return value === undefined || (key === "unknown" && value === 0) ? [] : [{ key, value }];
  });
  const usage = pending ? loadingUsage !== false : memory !== undefined || disk !== undefined;
  return (
    <section
      aria-label={pending ? undefined : t`Summary`}
      aria-hidden={pending || undefined}
      data-summary-strip={pending ? "loading" : ""}
      className="@container/strip rounded-xl border bg-card px-[23px] py-4 max-sm:px-4"
    >
      <div
        className={cn(
          "grid min-w-0 gap-x-5 gap-y-3",
          usage ? "@4xl/strip:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]" : undefined,
        )}
      >
        <StateCounts
          counts={places.map(({ key, value }) => ({
            key,
            state: key === "unknown" ? "offline" : key,
            label: label[key],
            value,
          }))}
          loading={pending}
        />
        {usage && (
          <dl className="grid min-w-0 grid-cols-1 gap-x-5 gap-y-3 border-t @sm/strip:grid-cols-2 pt-3 @4xl/strip:border-t-0 @4xl/strip:border-l @4xl/strip:pt-0 @4xl/strip:pl-5">
            {pending && (
              <>
                <Total id="memory" term={t`Memory in use`} loading />
                <Total id="disk" term={t`Disk in use`} loading />
              </>
            )}
            {!pending && memory !== undefined && (
              <Total
                id="memory"
                term={t`Memory in use`}
                used={memory.reported > 0 ? bytes(memory.usedBytes) : undefined}
                limit={memory.allocatedBytes > 0 ? bytes(memory.allocatedBytes) : undefined}
                share={
                  memory.reported > 0 && memory.allocatedBytes > 0
                    ? share(memory.usedBytes, memory.allocatedBytes)
                    : undefined
                }
                missing={t`no live values`}
              />
            )}
            {!pending && disk !== undefined && (
              <Total
                id="disk"
                term={t`Disk in use`}
                used={disk.measured > 0 ? bytes(disk.usedBytes) : undefined}
                // Some servers without a disk limit: the sum has no scale.
                limit={
                  disk.unlimited === 0 && disk.allocatedBytes > 0
                    ? bytes(disk.allocatedBytes)
                    : undefined
                }
                share={
                  disk.measured > 0 && disk.unlimited === 0 && disk.allocatedBytes > 0
                    ? share(disk.usedBytes, disk.allocatedBytes)
                    : undefined
                }
                missing={t`not measured yet`}
              />
            )}
          </dl>
        )}
      </div>
    </section>
  );
}

function Total({
  id,
  term,
  used,
  limit,
  share: value,
  missing,
  loading,
}: {
  id: "memory" | "disk";
  term: string;
  used?: string | undefined;
  limit?: string | undefined;
  share?: number | undefined;
  missing?: string;
  loading?: boolean;
}) {
  const { t } = useLingui();
  return (
    <div className="flex min-w-0 flex-col gap-0.5" data-summary={id}>
      <dt className="text-xs break-words text-muted-foreground">{term}</dt>
      <dd className="flex min-w-0 flex-col gap-1">
        <span className="flex min-w-0 flex-wrap items-baseline gap-x-1.5 leading-7">
          {loading === true ? (
            <span className="flex h-7 items-center">
              <Skeleton className="h-4 w-24" />
            </span>
          ) : used !== undefined ? (
            <span className="text-lg font-[650] tabular-nums">{used}</span>
          ) : (
            <>
              <span aria-hidden="true" className="text-lg font-[650] text-faint-foreground">
                —
              </span>
              <span className="text-xs text-muted-foreground">{missing}</span>
            </>
          )}
          {used !== undefined && (
            <span className="text-xs text-muted-foreground tabular-nums">
              {limit !== undefined ? `/ ${limit}` : t`no overall limit`}
            </span>
          )}
        </span>
        {loading === true ? (
          <Skeleton className="h-[5px] max-w-40" />
        ) : value !== undefined ? (
          <UsageBar share={value} metric={id} className="max-w-40" />
        ) : (
          // Without a limit or a value there is no scale: an empty track would read
          // as "0 %". Its line stays, so both totals and the skeleton are one height.
          <span aria-hidden="true" className="block h-[5px]" />
        )}
      </dd>
    </div>
  );
}
