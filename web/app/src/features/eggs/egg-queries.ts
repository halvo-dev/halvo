import { infiniteQueryOptions, queryOptions } from "@tanstack/react-query";
import { api, type Schemas, unwrap } from "@/lib/api";

export const EGG_PAGE_SIZE = 25;
/** Polling interval of the admin server page while an install is pending or running. */
export const INSTALL_POLL_MS = 2_000;
/** How often the admin page follows a pending or forced deletion until it ends (D32). */
export const DELETION_POLL_MS = 3_000;

/** What decides which fields an export leaves out. */
export interface EggExportOptions {
  format: Schemas["EggExportFormat"];
  include_hidden_defaults: boolean;
}

export const eggKeys = {
  all: ["eggs"] as const,
  list: () => [...eggKeys.all, "list"] as const,
  options: () => [...eggKeys.all, "options"] as const,
  detail: (eggId: string) => [...eggKeys.all, "detail", eggId] as const,
  exportReport: (eggId: string, options: EggExportOptions) =>
    [...eggKeys.all, "export-report", eggId, options] as const,
  serverName: (serverId: string) => [...eggKeys.all, "server-name", serverId] as const,
  /** The mutation of applyEggUpdates. */
  updates: () => ["egg-updates"] as const,
  preview: (importId: string) => ["egg-imports", importId] as const,
};

export const eggListQueryOptions = infiniteQueryOptions({
  queryKey: eggKeys.list(),
  queryFn: ({ pageParam }) =>
    unwrap(
      api.GET("/api/application/eggs", {
        params: {
          query: {
            limit: EGG_PAGE_SIZE,
            ...(pageParam !== undefined ? { cursor: pageParam } : {}),
          },
        },
      }),
    ),
  initialPageParam: undefined as string | undefined,
  getNextPageParam: (page) => page.next_cursor ?? undefined,
  retry: false,
});

/** The egg select of server creation: up to 100 eggs per page, more on demand. */
export const eggOptionsQueryOptions = infiniteQueryOptions({
  queryKey: eggKeys.options(),
  queryFn: ({ pageParam }) =>
    unwrap(
      api.GET("/api/application/eggs", {
        params: {
          query: { limit: 100, ...(pageParam !== undefined ? { cursor: pageParam } : {}) },
        },
      }),
    ),
  initialPageParam: undefined as string | undefined,
  getNextPageParam: (page) => page.next_cursor ?? undefined,
  retry: false,
});

export function eggQueryOptions(eggId: string) {
  return queryOptions({
    queryKey: eggKeys.detail(eggId),
    queryFn: () =>
      unwrap(api.GET("/api/application/eggs/{egg_id}", { params: { path: { egg_id: eggId } } })),
    retry: false,
  });
}

export function importPreviewQueryOptions(importId: string) {
  return queryOptions({
    queryKey: eggKeys.preview(importId),
    queryFn: () =>
      unwrap(
        api.GET("/api/application/egg-imports/{import_id}", {
          params: { path: { import_id: importId } },
        }),
      ),
    // A preview never changes; it only expires.
    staleTime: Number.POSITIVE_INFINITY,
    retry: false,
  });
}

/** What the chosen format cannot carry; asked again for every opened sheet. */
export function eggExportReportQueryOptions(eggId: string, options: EggExportOptions) {
  return queryOptions({
    queryKey: eggKeys.exportReport(eggId, options),
    queryFn: () =>
      unwrap(
        api.GET("/api/application/eggs/{egg_id}/export/report", {
          params: { path: { egg_id: eggId }, query: options },
        }),
      ),
    gcTime: 0,
    retry: false,
  });
}
