// SPEC-0012 D13, D49(1) (TASK-0118): while a panel update runs, the panel
// answers 503 `maintenance` with `Retry-After` to every non-public request,
// except the sign-in steps and sessions of admins holding
// admin.updates.manage (they keep working). Every such answer, from any
// request, lands here: the app shows one notice and, after the given wait,
// refetches the active queries. A request answered again with `maintenance`
// shows the notice again.
import type { QueryClient } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";
import { isApiError, setMaintenanceHandler } from "@/lib/api";

/** Without a usable `Retry-After` the app waits this long. */
export const DEFAULT_RETRY_SECONDS = 30;
/** Bounds of the wait, whatever the header says (a broken header must not stall or flood). */
export const MIN_RETRY_SECONDS = 5;
export const MAX_RETRY_SECONDS = 600;

export interface MaintenanceState {
  /** The wait announced by the panel (bounded), in seconds. */
  retryAfterSeconds: number;
  /** When the app tries again (ms since the epoch). */
  retryAt: number;
}

let current: MaintenanceState | undefined;
const listeners = new Set<() => void>();

function emit() {
  for (const listener of listeners) listener();
}

export function boundedRetrySeconds(seconds: number | undefined): number {
  if (seconds === undefined || !Number.isFinite(seconds)) return DEFAULT_RETRY_SECONDS;
  return Math.min(MAX_RETRY_SECONDS, Math.max(MIN_RETRY_SECONDS, Math.ceil(seconds)));
}

/**
 * Records a `maintenance` answer. The first answer sets the retry time; later
 * answers before it (other requests, polls) leave it alone, so the timed
 * retry is not pushed further out by every 503 (D13).
 */
export function reportMaintenance(retryAfterSeconds: number | undefined, now = Date.now()): void {
  if (current !== undefined) return;
  const seconds = boundedRetrySeconds(retryAfterSeconds);
  current = { retryAfterSeconds: seconds, retryAt: now + seconds * 1000 };
  emit();
}

export function clearMaintenance(): void {
  if (current === undefined) return;
  current = undefined;
  emit();
}

export function maintenanceState(): MaintenanceState | undefined {
  return current;
}

/**
 * A `refetchInterval` that pauses while maintenance is reported or the
 * query's last answer was `maintenance`: the timed retry refetches it after
 * `Retry-After` instead of the page's own poll (D13).
 */
export function pollUnlessMaintenance(intervalMs: number | false, error: unknown): number | false {
  if (intervalMs === false) return false;
  if (current !== undefined) return false;
  if (isApiError(error, "maintenance")) return false;
  return intervalMs;
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** The current maintenance notice, or undefined while the panel answers normally. */
export function useMaintenance(): MaintenanceState | undefined {
  return useSyncExternalStore(subscribe, maintenanceState, maintenanceState);
}

/**
 * Ends the notice and refetches every active query (the pages show their
 * data again, or the notice comes back with the next `maintenance` answer).
 */
export function retryAfterMaintenance(queryClient: QueryClient): void {
  clearMaintenance();
  void queryClient.invalidateQueries({ refetchType: "active" });
}

let uninstallCurrent: (() => void) | undefined;

/**
 * Wires the api client's 503 `maintenance` answers to the notice and its timed
 * retry. There is one notice, so a new install replaces the previous one.
 */
export function installMaintenanceRetry(queryClient: QueryClient): () => void {
  uninstallCurrent?.();
  let timer: ReturnType<typeof setTimeout> | undefined;
  const schedule = () => {
    clearTimeout(timer);
    const state = current;
    if (state === undefined) return;
    timer = setTimeout(
      () => {
        if (current === state) retryAfterMaintenance(queryClient);
      },
      Math.max(0, state.retryAt - Date.now()),
    );
  };
  const unsubscribe = subscribe(schedule);
  setMaintenanceHandler({
    report: (seconds) => reportMaintenance(seconds),
    // The panel answered a gated request normally: maintenance is over. The
    // notice goes and what failed with `maintenance` is fetched again now.
    end: () => {
      if (current === undefined) return;
      clearMaintenance();
      void queryClient.invalidateQueries({
        predicate: (query) => isApiError(query.state.error, "maintenance"),
      });
    },
  });
  const uninstall = () => {
    clearTimeout(timer);
    unsubscribe();
    setMaintenanceHandler(undefined);
    if (uninstallCurrent === uninstall) uninstallCurrent = undefined;
  };
  uninstallCurrent = uninstall;
  return uninstall;
}
