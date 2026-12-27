import { infiniteQueryOptions, queryOptions } from "@tanstack/react-query";
import { api, type Schemas, unwrap } from "@/lib/api";

export type AdminUser = Schemas["AdminUser"];
export type AdminUserUpdate = Schemas["AdminUserUpdate"];
export type UserListEntry = Schemas["UserDirectoryEntry"];

export const USER_PAGE_SIZE = 50;
/** UserQuery: a prefix of at least 2 characters (D23); shorter is no search. */
export const USER_QUERY_MIN = 2;

export interface UserFilters {
  query: string;
  status: "all" | "active" | "suspended";
  kind: "all" | "root" | "other";
  roleId: string;
}

/** The users list filters as URL search params (`?q=&status=&kind=&role=`). */
export interface UserSearch {
  q?: string | undefined;
  status?: "active" | "suspended" | undefined;
  kind?: "root" | "other" | undefined;
  role?: string | undefined;
}

/**
 * Filters are part of the URL like every list filter (docs/design/patterns.md
 * "Filters and search"): a filtered list can be linked and survives a reload.
 */
export function validateUserSearch(search: Record<string, unknown>): UserSearch {
  const out: UserSearch = {};
  if (typeof search.q === "string" && search.q !== "") out.q = search.q;
  if (search.status === "active" || search.status === "suspended") out.status = search.status;
  if (search.kind === "root" || search.kind === "other") out.kind = search.kind;
  if (typeof search.role === "string" && /^rol_[0-9a-z]{26}$/.test(search.role)) {
    out.role = search.role;
  }
  return out;
}

export function userFiltersOf(search: UserSearch): UserFilters {
  return {
    query: search.q ?? "",
    status: search.status ?? "all",
    kind: search.kind ?? "all",
    roleId: search.role ?? "",
  };
}

export function userSearchOf(filters: UserFilters): UserSearch {
  return {
    ...(filters.query !== "" ? { q: filters.query } : {}),
    ...(filters.status !== "all" ? { status: filters.status } : {}),
    ...(filters.kind !== "all" ? { kind: filters.kind } : {}),
    ...(filters.roleId !== "" ? { role: filters.roleId } : {}),
  };
}

export const userKeys = {
  all: ["admin", "users"] as const,
  list: (filters: UserFilters) => [...userKeys.all, "list", filters] as const,
  detail: (userId: string) => [...userKeys.all, "detail", userId] as const,
  apiKeys: (userId: string) => [...userKeys.all, "api-keys", userId] as const,
  sshKeys: (userId: string) => [...userKeys.all, "ssh-keys", userId] as const,
  identities: (userId: string) => [...userKeys.all, "identities", userId] as const,
};

/** The query parameters of the filters (empty filters are omitted). */
export function userListQuery(filters: UserFilters) {
  const query = filters.query.trim();
  return {
    ...(query.length >= USER_QUERY_MIN ? { query } : {}),
    ...(filters.status !== "all" ? { suspended: filters.status === "suspended" } : {}),
    ...(filters.kind !== "all" ? { root_admin: filters.kind === "root" } : {}),
    ...(filters.roleId !== "" ? { role_id: filters.roleId } : {}),
  };
}

export function userListQueryOptions(filters: UserFilters) {
  return infiniteQueryOptions({
    queryKey: userKeys.list(filters),
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/api/application/users", {
          params: {
            query: {
              ...userListQuery(filters),
              limit: USER_PAGE_SIZE,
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

export function readAdminUser(userId: string): Promise<AdminUser> {
  return unwrap(
    api.GET("/api/application/users/{user_id}", { params: { path: { user_id: userId } } }),
  );
}

export function adminUserQueryOptions(userId: string) {
  return queryOptions({
    queryKey: userKeys.detail(userId),
    queryFn: () => readAdminUser(userId),
    retry: false,
  });
}

// Every reading of a user's keys is recorded in the activity log. So they are
// asked for once, when somebody opens the list, and not again by themselves.
const READ_ONCE = {
  staleTime: Number.POSITIVE_INFINITY,
  refetchOnWindowFocus: false,
  refetchOnReconnect: false,
  retry: false,
} as const;

export function userApiKeysQueryOptions(userId: string) {
  return infiniteQueryOptions({
    queryKey: userKeys.apiKeys(userId),
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/api/application/users/{user_id}/api-keys", {
          params: {
            path: { user_id: userId },
            query: {
              limit: USER_PAGE_SIZE,
              ...(pageParam !== undefined ? { cursor: pageParam } : {}),
            },
          },
        }),
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (page) => page.next_cursor ?? undefined,
    ...READ_ONCE,
  });
}

export function userSshKeysQueryOptions(userId: string) {
  return queryOptions({
    queryKey: userKeys.sshKeys(userId),
    queryFn: () =>
      unwrap(
        api.GET("/api/application/users/{user_id}/ssh-keys", {
          params: { path: { user_id: userId } },
        }),
      ),
    ...READ_ONCE,
  });
}

/** The linked sign-in providers of a user (at most one link per provider, so no pages). */
export function userIdentitiesQueryOptions(userId: string) {
  return queryOptions({
    queryKey: userKeys.identities(userId),
    queryFn: () =>
      unwrap(
        api.GET("/api/application/users/{user_id}/identities", {
          params: { path: { user_id: userId } },
        }),
      ),
    retry: false,
  });
}
