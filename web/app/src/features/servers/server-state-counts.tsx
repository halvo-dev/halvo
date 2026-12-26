import { useLingui } from "@lingui/react/macro";
import { Skeleton } from "@/components/ui/skeleton";
import { type MapState, StateLabel } from "@/components/ui/state-mark";
import { cn } from "@/lib/utils";

export interface StateCount {
  /** `data-count` for tests. */
  key: string;
  state: MapState;
  label: string;
  value: number;
}

/**
 * How many servers are in each state: per state the map symbol, its words and
 * the number right beside them. Every state keeps its place, so nothing jumps;
 * a zero is quiet, so the states that need attention stand out (rule 8: muted
 * text instead of more emphasis). Used by the dashboard and the summary strip
 * of both server lists.
 */
export function StateCounts({
  label,
  counts,
  loading,
}: {
  /** Names the list where no heading does. */
  label?: string | undefined;
  counts: readonly StateCount[];
  /** Placeholders for the numbers, in the loaded size. */
  loading?: boolean;
}) {
  const { i18n } = useLingui();
  const number = new Intl.NumberFormat(i18n.locale);
  return (
    <dl
      aria-label={label}
      className="grid min-w-0 grid-cols-[repeat(auto-fill,minmax(9.5rem,1fr))] content-start gap-x-4 gap-y-1.5"
    >
      {counts.map(({ key, state, label: name, value }) => {
        const zero = value === 0;
        return (
          <div
            key={key}
            data-count={key}
            data-summary={key}
            className="flex min-w-0 items-baseline gap-2 py-0.5"
          >
            <dt className="min-w-0">
              <StateLabel
                state={state}
                pulse={false}
                className={cn(zero && "text-muted-foreground")}
              >
                {name}
              </StateLabel>
            </dt>
            <dd
              data-zero={zero ? "" : undefined}
              className={cn(
                "shrink-0 text-base font-[650] tabular-nums",
                zero && "font-normal text-faint-foreground",
              )}
            >
              {loading === true ? (
                <Skeleton className="inline-block h-3.5 w-2.5 align-baseline" />
              ) : (
                number.format(value)
              )}
            </dd>
          </div>
        );
      })}
    </dl>
  );
}
