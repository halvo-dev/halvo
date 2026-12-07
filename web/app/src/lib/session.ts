import type { Permission } from "@halvo/permissions";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { adminGrantsQueryOptions } from "@/lib/admin-grants";
import { api, type Server, unwrap } from "@/lib/api";
import { type CurrentUser, canPerform, type NodeTarget } from "@/lib/permissions";

export const sessionQueryKey = ["session"] as const;

export const sessionQueryOptions = queryOptions({
  queryKey: sessionQueryKey,
  queryFn: () => unwrap(api.GET("/api/client/auth/session")),
  staleTime: 60_000,
  retry: false,
});

/**
 * The signed-in user with their effective admin grants (SPEC-0010 D53) once
 * loaded. Only valid below the `_app` route, which loads the session first.
 */
export function useCurrentUser(): CurrentUser | undefined {
  const user = useQuery(sessionQueryOptions).data?.user;
  const grants = useQuery(adminGrantsQueryOptions(user?.id)).data;
  return useMemo(
    () =>
      user === undefined
        ? undefined
        : grants === undefined
          ? user
          : { ...user, adminGrants: grants },
    [user, grants],
  );
}

/**
 * Whether the signed-in user holds an admin permission (SPEC-0010 D53), or
 * "pending" while the session or a role holder's grants are still loading.
 * Pages whose whole content is one admin action use it to show a loading
 * state instead of a flash of "no access"; it follows a refetch after a 403,
 * so a revoked grant hides the content at once.
 */
export function useAdminPermission(
  permission: Permission,
  target?: Server | NodeTarget,
): boolean | "pending" {
  const session = useQuery(sessionQueryOptions);
  const user = session.data?.user;
  const grants = useQuery(adminGrantsQueryOptions(user?.id));
  if (user === undefined) return session.isError ? false : "pending";
  if (user.root_admin) return true;
  if (grants.data === undefined) return grants.isError ? false : "pending";
  return canPerform({ ...user, adminGrants: grants.data }, permission, target);
}
