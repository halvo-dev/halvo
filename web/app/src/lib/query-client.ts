import { QueryClient } from "@tanstack/react-query";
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

export function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        staleTime: DEFAULT_STALE_TIME_MS,
        refetchOnWindowFocus: false,
        retry: shouldRetry,
        retryDelay,
      },
    },
  });
}
