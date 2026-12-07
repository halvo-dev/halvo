// Queries of the SPEC-0011 mount operations (TASK-0109). A mount's host path is
// admin-only data (admin.mounts.read) but no secret, so the shared cache is fine;
// server-facing lists never carry a host path (ServerMount).
import { infiniteQueryOptions, queryOptions } from "@tanstack/react-query";
import { api, unwrap } from "@/lib/api";

export const MOUNT_PAGE_SIZE = 100;

export const mountKeys = {
  all: ["mounts"] as const,
  list: () => [...mountKeys.all, "list"] as const,
  detail: (mountId: string) => [...mountKeys.all, "detail", mountId] as const,
  adminServer: (serverId: string) => [...mountKeys.all, "admin-server", serverId] as const,
  server: (serverId: string) => [...mountKeys.all, "server", serverId] as const,
};

export const mountListQueryOptions = infiniteQueryOptions({
  queryKey: mountKeys.list(),
  queryFn: ({ pageParam }) =>
    unwrap(
      api.GET("/api/application/mounts", {
        params: {
          query: {
            limit: MOUNT_PAGE_SIZE,
            ...(pageParam !== undefined ? { cursor: pageParam } : {}),
          },
        },
      }),
    ),
  initialPageParam: undefined as string | undefined,
  getNextPageParam: (page) => page.next_cursor ?? undefined,
  retry: false,
});

export function mountQueryOptions(mountId: string) {
  return queryOptions({
    queryKey: mountKeys.detail(mountId),
    queryFn: () =>
      unwrap(
        api.GET("/api/application/mounts/{mount_id}", {
          params: { path: { mount_id: mountId } },
        }),
      ),
    retry: false,
  });
}

/** `GET /api/application/servers/{id}/mounts`: every fitting mount with `enabled`. */
export function adminServerMountsQueryOptions(serverId: string) {
  return queryOptions({
    queryKey: mountKeys.adminServer(serverId),
    queryFn: () =>
      unwrap(
        api.GET("/api/application/servers/{server_id}/mounts", {
          params: { path: { server_id: serverId } },
        }),
      ),
    retry: false,
  });
}

/** `GET /api/client/servers/{id}/mounts`: enabled and user-mountable fitting mounts. */
export function serverMountsQueryOptions(serverId: string) {
  return queryOptions({
    queryKey: mountKeys.server(serverId),
    queryFn: () =>
      unwrap(
        api.GET("/api/client/servers/{server_id}/mounts", {
          params: { path: { server_id: serverId } },
        }),
      ),
    retry: false,
  });
}
