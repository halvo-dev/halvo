// Queries of the SPEC-0005 admin operations. The admin server list and the user
// directory carry no secrets, so they may use the shared query cache; the
// AdminServer (hidden values) stays page-local (S-13, admin-server-page.tsx).

import type { operations } from "@halvo/api-client";
import { infiniteQueryOptions, queryOptions } from "@tanstack/react-query";
import { api, unwrap } from "@/lib/api";

export const ADMIN_SERVER_PAGE_SIZE = 50;
export const NODE_ALLOCATION_PAGE_SIZE = 100;
/** D23: the directory searches with at least two characters. */
export const USER_QUERY_MIN = 2;

/** TASK-0321: the contract's state filter of the admin list. */
export type AdminServerStateFilter = NonNullable<
  NonNullable<operations["listAdminServers"]["parameters"]["query"]>["state"]
>;

export const ADMIN_SERVER_STATES: readonly AdminServerStateFilter[] = [
  "running",
  "transitioning",
  "offline",
  "installing",
  "suspended",
  "unknown",
];

/** More filters of the admin list (TASK-0321): one egg's or one state's servers. */
export interface AdminServerMoreFilters {
  eggId?: string | undefined;
  state?: AdminServerStateFilter | undefined;
}

export const adminKeys = {
  servers: (
    query: string,
    nodeId: string | undefined,
    ownerId?: string,
    more?: AdminServerMoreFilters,
  ) =>
    [
      "admin-servers",
      "list",
      query,
      nodeId ?? "",
      ownerId ?? "",
      more?.eggId ?? "",
      more?.state ?? "",
    ] as const,
  allServers: ["admin-servers"] as const,
  users: (query: string) => ["users", "directory", query] as const,
  nodeAllocations: (nodeId: string) => ["nodes", "detail", nodeId, "allocations"] as const,
};

/**
 * `GET /api/application/servers` (D22): search on name, ID prefix, external
 * ID, ip:port; optionally one node's or one owner's servers (audit J-13).
 */
export function adminServerListQueryOptions(
  query: string,
  nodeId?: string,
  ownerId?: string,
  more?: AdminServerMoreFilters,
) {
  return infiniteQueryOptions({
    queryKey: adminKeys.servers(query, nodeId, ownerId, more),
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/api/application/servers", {
          params: {
            query: {
              limit: ADMIN_SERVER_PAGE_SIZE,
              ...(query !== "" ? { query } : {}),
              ...(nodeId !== undefined ? { node_id: nodeId } : {}),
              ...(ownerId !== undefined ? { owner_id: ownerId } : {}),
              ...(more?.eggId !== undefined ? { egg_id: more.eggId } : {}),
              ...(more?.state !== undefined ? { state: more.state } : {}),
              ...(pageParam !== undefined ? { cursor: pageParam } : {}),
            },
          },
        }),
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (page) => page.next_cursor ?? undefined,
    retry: false,
  });
}

/** `GET /api/application/users` (D23) for the owner picker. */
export function userDirectoryQueryOptions(query: string) {
  return queryOptions({
    queryKey: adminKeys.users(query),
    queryFn: () =>
      unwrap(api.GET("/api/application/users", { params: { query: { query, limit: 20 } } })),
    enabled: query.length >= USER_QUERY_MIN,
    retry: false,
    staleTime: 30_000,
  });
}

export interface NodeAllocationFilter {
  ip: string;
  port: string;
  assigned: "all" | "free" | "assigned";
}

export const NO_FILTER: NodeAllocationFilter = { ip: "", port: "", assigned: "all" };

/** `GET /api/application/nodes/{node_id}/allocations` (§ Behavior 1.1). */
export function nodeAllocationsQueryOptions(nodeId: string, filter: NodeAllocationFilter) {
  return infiniteQueryOptions({
    queryKey: [...adminKeys.nodeAllocations(nodeId), filter] as const,
    queryFn: ({ pageParam }) => {
      const port = Number(filter.port);
      return unwrap(
        api.GET("/api/application/nodes/{node_id}/allocations", {
          params: {
            path: { node_id: nodeId },
            query: {
              limit: NODE_ALLOCATION_PAGE_SIZE,
              ...(filter.ip.trim() !== "" ? { ip: filter.ip.trim() } : {}),
              ...(filter.port.trim() !== "" && Number.isInteger(port) ? { port } : {}),
              ...(filter.assigned !== "all" ? { assigned: filter.assigned === "assigned" } : {}),
              ...(pageParam !== undefined ? { cursor: pageParam } : {}),
            },
          },
        }),
      );
    },
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (page) => page.next_cursor ?? undefined,
    retry: false,
  });
}
