// One paginated activity timeline (SPEC-0008 D4, TASK-0286) for the server
// activity, the account activity and the admin audit log: loading, error with
// retry, empty, "load older" with the focus on the first new event, and a
// failed "load older" that keeps the loaded pages. The caller owns the query
// (key and request).
import { Trans, useLingui } from "@lingui/react/macro";
import { type QueryKey, useInfiniteQuery } from "@tanstack/react-query";
import { HistoryIcon } from "lucide-react";
import { type ReactNode, useState } from "react";
import { LoadError } from "@/components/load-error";
import { EmptyState } from "@/components/ui/empty-state";
import { LoadMoreButton } from "@/components/ui/load-more";
import { Skeleton } from "@/components/ui/skeleton";
import { ActivityTimeline } from "@/features/activity/activity-event-list";
import { type AnyActivityEvent, withSubuserNames } from "@/features/activity/activity-model";
import { failureText } from "@/lib/form-errors";
import { cn } from "@/lib/utils";

/** The page size of the activity lists (the panel allows ≤ 100). */
export const ACTIVITY_PAGE_SIZE = 50;

export interface ActivityPage {
  data: AnyActivityEvent[];
  next_cursor: string | null;
}

export function ActivityFeed({
  queryKey,
  fetchPage,
  label,
  loadingText,
  errorTitle,
  empty,
  emptyDescription,
  emptyAction,
  filtered = false,
  headingLevel = 2,
  subuserNames,
}: {
  queryKey: QueryKey;
  fetchPage: (cursor: string | undefined) => Promise<ActivityPage>;
  /** Accessible name of the timeline. */
  label: string;
  loadingText: string;
  errorTitle: string;
  empty: ReactNode;
  emptyDescription?: ReactNode;
  emptyAction?: ReactNode;
  /** A filtered view: the empty state shows the search vignette. */
  filtered?: boolean;
  headingLevel?: 2 | 3;
  /** Server activity: subuser e-mails by `sub_…` ID (TASK-0438). */
  subuserNames?: ReadonlyMap<string, string> | undefined;
}) {
  const { t, i18n } = useLingui();
  const query = useInfiniteQuery({
    queryKey,
    queryFn: ({ pageParam }) => fetchPage(pageParam),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.next_cursor ?? undefined,
    retry: false,
  });
  const [focusEventId, setFocusEventId] = useState<number | undefined>(undefined);

  async function loadOlder(firstNewIndex: number) {
    const result = await query.fetchNextPage();
    if (result.isError) return;
    // Focus the first event of the new page: the button may be gone (last page).
    const first = result.data?.pages.flatMap((page) => page.data)[firstNewIndex];
    if (first !== undefined) setFocusEventId(first.id);
  }

  if (query.isPending) {
    return (
      <div aria-busy="true" className="flex flex-col gap-2" data-activity-loading="">
        <p role="status" className="sr-only">
          {loadingText}
        </p>
        <Skeleton className="mx-1 h-4 w-28" />
        <div className="flex flex-col divide-y rounded-xl border bg-card">
          {[64, 48, 72, 56, 40].map((width) => (
            <div key={width} className="flex items-center gap-3 px-4 py-3 xl:px-[23px]">
              <Skeleton className="size-4 rounded-sm" />
              <Skeleton className={cn("h-3.5 max-w-full", skeletonWidths[width])} />
              <Skeleton className="ml-auto h-3 w-12" />
            </div>
          ))}
        </div>
      </div>
    );
  }
  if (query.data === undefined) {
    return <LoadError title={errorTitle} error={query.error} onRetry={() => query.refetch()} />;
  }

  const events = withSubuserNames(
    query.data.pages.flatMap((page) => page.data),
    subuserNames,
  );
  if (events.length === 0) {
    return (
      <EmptyState
        data-empty="activity"
        {...(filtered ? { vignette: "search" as const } : { icon: <HistoryIcon /> })}
        titleAs={headingLevel === 3 ? "h3" : "h2"}
        title={empty}
        description={emptyDescription}
        action={emptyAction}
      />
    );
  }
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <ActivityTimeline
        events={events}
        label={label}
        focusEventId={focusEventId}
        headingLevel={headingLevel}
      />
      {query.isFetchNextPageError && (
        <p role="alert" className="text-sm break-words text-destructive">
          {failureText(i18n, query.error, t`More activity could not be loaded. Try again.`)}
        </p>
      )}
      {query.hasNextPage && (
        <LoadMoreButton pending={query.isFetchingNextPage} onLoad={() => loadOlder(events.length)}>
          <Trans>Load older activity</Trans>
        </LoadMoreButton>
      )}
    </div>
  );
}

/** Static widths of the skeleton lines (classes must be literal for Tailwind). */
const skeletonWidths: Record<number, string> = {
  64: "w-64",
  48: "w-48",
  72: "w-72",
  56: "w-56",
  40: "w-40",
};

/** The `<select>` options of an event filter: localized label, sorted by it. */
export function eventOptions(
  names: readonly string[],
  label: (name: string) => string,
  locale: string,
): { value: string; label: string }[] {
  const collator = new Intl.Collator(locale);
  const labels = names.map((name) => label(name));
  // Two events with the same description stay distinguishable by their name.
  const repeated = new Set(labels.filter((text, index) => labels.indexOf(text) !== index));
  return names
    .map((name, index) => {
      const text = labels[index] ?? name;
      return { value: name, label: repeated.has(text) ? `${text} (${name})` : text };
    })
    .sort((a, b) => collator.compare(a.label, b.label) || (a.value < b.value ? -1 : 1));
}
