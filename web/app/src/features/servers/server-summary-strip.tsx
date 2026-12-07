import { useLingui } from "@lingui/react/macro";
import { useSyncExternalStore } from "react";
import { Skeleton } from "@/components/ui/skeleton";
import { StateMark } from "@/components/ui/state-mark";
import { share } from "@/features/resources/resource-model";
import type { ServerSummary, ServerTone } from "@/features/servers/server-overview-model";
import { Meter } from "@/features/servers/server-usage";
import { formatBytes, getUnitSystem, subscribeUnitSystem } from "@/lib/format";
import { cn } from "@/lib/utils";

// TASK-0278 AC-01: a quiet strip above the list with the key numbers of the
// listed servers. Only the list's own data; a value the list cannot know is a
// dash, never a zero.
//
// TASK-0432 AC-04: every state is a fixed column in a fixed order (a zero is
// muted, it does not disappear), so the strip never changes shape; numbers,
// not sentences. Memory and disk show "in use / limit" only where the viewer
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

const NO_COUNTS: ServerSummary["counts"] = {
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
}: {
  counts?: ServerSummary["counts"] | undefined;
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
}) {
  const counts = countsProp ?? NO_COUNTS;
  const pending = loading === true;
  const { t, i18n } = useLingui();
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const bytes = (value: number) => formatBytes(value, i18n.locale, units);
  const number = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const label: Record<ServerTone, string> = {
    running: t`Running`,
    starting: t`Starting or stopping`,
    installing: t`Installing`,
    error: t`Failed`,
    offline: t`Offline`,
  };
  const usage = pending ? loadingUsage !== false : memory !== undefined || disk !== undefined;
  return (
    <section
      aria-label={pending ? undefined : t`Summary`}
      aria-hidden={pending || undefined}
      data-summary-strip={pending ? "loading" : ""}
      className="@container/strip rounded-xl border bg-panel px-4 py-3 shadow-sm"
    >
      <div
        className={cn(
          "grid min-w-0 gap-x-5 gap-y-3",
          usage ? "@4xl/strip:grid-cols-[auto_minmax(0,1fr)]" : undefined,
        )}
      >
        <dl className="grid min-w-0 grid-cols-3 gap-x-5 gap-y-3 @md/strip:grid-cols-5 @4xl/strip:grid-cols-[repeat(5,minmax(5.5rem,auto))]">
          {SUMMARY_TONES.map((tone) => {
            const zero = counts[tone] === 0;
            return (
              // pb-2: as tall as a usage column (value line + meter), so the
              // strip keeps its height with or without the usage part.
              <div key={tone} className="flex min-w-0 flex-col gap-0.5 pb-2" data-summary={tone}>
                <dt className="flex min-w-0 items-center gap-1.5 text-xs text-muted-foreground">
                  <StateMark state={tone} pulse={false} />
                  <span className="min-w-0 break-words">{label[tone]}</span>
                </dt>
                <dd
                  data-zero={zero ? "" : undefined}
                  className={cn(
                    "text-lg leading-7 font-[650] tabular-nums",
                    zero && "text-faint-foreground",
                    tone === "error" && !zero && "text-destructive",
                  )}
                >
                  {pending ? (
                    <span className="flex h-7 items-center">
                      <Skeleton className="h-4 w-6" />
                    </span>
                  ) : (
                    number(counts[tone])
                  )}
                </dd>
              </div>
            );
          })}
        </dl>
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
  id: string;
  term: string;
  used?: string | undefined;
  limit?: string | undefined;
  share?: number | undefined;
  missing?: string;
  loading?: boolean;
  /** While loading: draw the usage part (the viewer's remembered variant). */
  loadingUsage?: boolean;
}) {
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
          {used !== undefined && limit !== undefined && (
            <span className="text-xs text-muted-foreground tabular-nums">/ {limit}</span>
          )}
        </span>
        <Meter value={value} className="w-full max-w-40" />
      </dd>
    </div>
  );
}
