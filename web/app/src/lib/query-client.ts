import { type Query, QueryClient } from "@tanstack/react-query";
import { ApiError } from "@/lib/api";

/**
 * Retries only what can heal by itself: network errors and 5xx, at most twice.
 * A 503 `maintenance` is not retried right away: the maintenance notice
 * refetches after the panel's `Retry-After` (SPEC-0012 D13, lib/maintenance.ts).
 */
export function shouldRetry(failureCount: number, error: unknown): boolean {
  if (error instanceof ApiError && error.status < 500) return false;
  if (error instanceof ApiError && error.code === "maintenance") return false;
  return failureCount < 2;
}

/**
 * TASK-0434 AC-05: the wait before each retry, 500 ms then 1 s (the library's
 * default is 1 s, 2 s): a failing read shows its error after about 1.5 s of
 * waiting plus three round trips instead of ~9 s. `failureCount` is 0 before
 * the first retry. Which errors are retried stays `shouldRetry`'s choice.
 */
export function retryDelay(failureCount: number): number {
  return failureCount === 0 ? 500 : 1_000;
}

/** How long fetched data counts as fresh (no refetch on mount) unless a query says otherwise. */
export const DEFAULT_STALE_TIME_MS = 30_000;

/**
 * TASK-0760: a read that failed and is on the page stays failed while it loads
 * again, by "Try again" or in the background. The library turns it back to
 * `isPending`, so the placeholder would replace the message, and the browser
 * would drop the focus from its button. With this, `isPending` is the first
 * load only, and `isError && isFetching` is another try.
 *
 * A read that nothing shows any more starts over: whoever opens that page
 * later sees the placeholder, not an old failure.
 */
export function keepFailures(queryClient: QueryClient): () => void {
  const failures = new WeakMap<Query, Error>();
  return queryClient.getQueryCache().subscribe((event) => {
    const { query } = event;
    if (event.type === "observerRemoved" && query.getObserversCount() === 0) failures.delete(query);
    if (event.type !== "updated") return;
    if (event.action.type === "fetch") {
      const error = failures.get(query);
      // In the same batch as the fetch: no component renders the state between.
      if (error !== undefined && query.state.status === "pending") {
        query.setState({ status: "error", error });
      }
    } else if (query.state.status !== "error" || query.state.error === null) {
      failures.delete(query);
    } else if (query.getObserversCount() > 0) {
      failures.set(query, query.state.error);
    }
  });
}

export function createQueryClient(): QueryClient {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: {
        staleTime: DEFAULT_STALE_TIME_MS,
        refetchOnWindowFocus: false,
        retry: shouldRetry,
        retryDelay,
      },
    },
  });
  keepFailures(queryClient);
  return queryClient;
}
