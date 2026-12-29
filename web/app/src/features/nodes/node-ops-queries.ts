// TASK-0596: what the node page asks a node to do or to report on request:
// Docker disk usage, image prune, diagnostics bundle and the daemon settings.
// A run is an answer the panel keeps ("latest run"); 404 means that there was
// none yet. While one is pending the page asks every 2 s and stays usable.
//
// The answer of a POST or PATCH goes into the cache at once. Whoever writes it
// cancels the query first: a GET that was sent before the request still carries
// the old state, would overwrite the answer, and polling would end on it.
import { queryOptions } from "@tanstack/react-query";
import { useState } from "react";
import { notInForce } from "@/features/nodes/node-daemon-model";
import { NODE_POLL_MS, nodeKeys } from "@/features/nodes/node-queries";
import { ApiError, api, isApiError, type Schemas, unwrap } from "@/lib/api";

export type DiskUsageRun = Schemas["NodeDockerDiskUsageRun"];
export type ImagePruneRun = Schemas["NodeImagePruneRun"];
export type DiagnosticsRun = Schemas["NodeDiagnosticsRun"];
export type DaemonSettings = Schemas["NodeDaemonSettings"];

/** The latest run, or null when there was none yet. */
async function latest<T>(load: Promise<T>): Promise<T | null> {
  try {
    return await load;
  } catch (error) {
    if (isApiError(error, "not_found")) return null;
    throw error;
  }
}

function whilePending(run: { state: Schemas["NodeRunState"] } | null | undefined): number | false {
  return run?.state === "pending" ? NODE_POLL_MS : false;
}

export function diskUsageQuery(nodeId: string) {
  return queryOptions({
    queryKey: [...nodeKeys.detail(nodeId), "docker-disk-usage"] as const,
    queryFn: () =>
      latest(
        unwrap(
          api.GET("/api/application/nodes/{node_id}/docker/disk-usage", {
            params: { path: { node_id: nodeId } },
          }),
        ),
      ),
    refetchInterval: (query) => whilePending(query.state.data),
    retry: false,
  });
}

export function imagePruneQuery(nodeId: string) {
  return queryOptions({
    queryKey: [...nodeKeys.detail(nodeId), "docker-image-prune"] as const,
    queryFn: () =>
      latest(
        unwrap(
          api.GET("/api/application/nodes/{node_id}/docker/image-prune", {
            params: { path: { node_id: nodeId } },
          }),
        ),
      ),
    refetchInterval: (query) => whilePending(query.state.data),
    retry: false,
  });
}

export function diagnosticsQuery(nodeId: string) {
  return queryOptions({
    queryKey: [...nodeKeys.detail(nodeId), "diagnostics"] as const,
    queryFn: () =>
      latest(
        unwrap(
          api.GET("/api/application/nodes/{node_id}/diagnostics", {
            params: { path: { node_id: nodeId } },
          }),
        ),
      ),
    refetchInterval: (query) => untilBundleEnds(query.state.data),
    retry: false,
  });
}

/** The panel keeps a bundle for an hour; after a restart of the panel it is gone too. */
const BUNDLE_KEPT_MS = 60 * 60_000;

/** When to ask again: soon during a run, and once the bundle is no longer kept. */
export function untilBundleEnds(run: DiagnosticsRun | null | undefined): number | false {
  if (run?.state !== "succeeded" || run.finished_at === null) return whilePending(run);
  const left = Date.parse(run.finished_at) + BUNDLE_KEPT_MS - Date.now();
  // Never faster than a run is polled, should the clocks differ.
  return Math.max(left, 30_000);
}

/** Whether the panel can still have this bundle. */
export function bundleKept(run: DiagnosticsRun, now: number): boolean {
  return run.finished_at !== null && Date.parse(run.finished_at) + BUNDLE_KEPT_MS > now;
}

/**
 * The value, or the last one there was while there is none. The panel answers
 * only with the latest run; the page keeps what an earlier one has shown.
 */
export function useLastKnown<T>(value: T | null): T | null {
  const [kept, setKept] = useState(value);
  if (value !== null && value !== kept) setKept(value);
  return value ?? kept;
}

/** The bundle as a file (a text attachment; the session cookie authorizes the plain link). */
export function diagnosticsDownloadHref(nodeId: string): string {
  return `/api/application/nodes/${encodeURIComponent(nodeId)}/diagnostics/download`;
}

/**
 * Whether the answer is final. The node answers for a change first and reports
 * the values in force after it, so an applied change can still come with the
 * former ones.
 */
function daemonSettled(settings: DaemonSettings | undefined): boolean {
  if (settings?.status === "applied") {
    return notInForce(settings.configured, settings.effective ?? []).length === 0;
  }
  return settings?.status !== "pending";
}

export function daemonSettingsQuery(nodeId: string) {
  return queryOptions({
    queryKey: [...nodeKeys.detail(nodeId), "daemon-settings"] as const,
    queryFn: () =>
      unwrap(
        api.GET("/api/application/nodes/{node_id}/daemon-settings", {
          params: { path: { node_id: nodeId } },
        }),
      ),
    refetchInterval: (query) => (daemonSettled(query.state.data) ? false : NODE_POLL_MS),
    retry: false,
  });
}

/**
 * Why an operation cannot be offered: the panel does not have it yet, or the
 * node's daemon does not, which an update changes. Undefined for every other
 * failure.
 */
export type Unavailable = "panel" | "node";

export function unavailableReason(error: unknown): Unavailable | undefined {
  if (!(error instanceof ApiError)) return undefined;
  if (error.code === "not_implemented") return "panel";
  return error.code === "feature_unavailable" ? "node" : undefined;
}
