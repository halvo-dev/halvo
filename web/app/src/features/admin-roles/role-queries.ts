import { queryOptions } from "@tanstack/react-query";
import type { Role } from "@/features/admin-roles/role-model";
import { api, unwrap } from "@/lib/api";

export const roleKeys = {
  all: ["admin", "roles"] as const,
  list: () => [...roleKeys.all, "list"] as const,
  detail: (roleId: string) => [...roleKeys.all, "detail", roleId] as const,
};

/**
 * Every role of the instance: at most 100 exist (D1, D24), so one page of 100
 * holds them all; a further cursor is still followed.
 */
async function fetchAllRoles(): Promise<Role[]> {
  const roles: Role[] = [];
  let cursor: string | undefined;
  for (let page = 0; page < 10; page += 1) {
    const result = await unwrap(
      api.GET("/api/application/roles", {
        params: { query: { limit: 100, ...(cursor !== undefined ? { cursor } : {}) } },
      }),
    );
    roles.push(...result.data);
    if (result.next_cursor === null) break;
    cursor = result.next_cursor;
  }
  return roles;
}

export const roleListQueryOptions = queryOptions({
  queryKey: roleKeys.list(),
  queryFn: fetchAllRoles,
  retry: false,
});

export function roleQueryOptions(roleId: string) {
  return queryOptions({
    queryKey: roleKeys.detail(roleId),
    queryFn: () =>
      unwrap(
        api.GET("/api/application/roles/{role_id}", { params: { path: { role_id: roleId } } }),
      ),
    retry: false,
  });
}
