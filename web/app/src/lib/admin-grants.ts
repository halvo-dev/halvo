import { type QueryClient, queryOptions } from "@tanstack/react-query";
import { api, type Schemas, setAdminForbiddenHandler, unwrap } from "@/lib/api";

// SPEC-0010 D53 (TASK-0179): the caller's effective admin grants, as the
// panel's authorizer computes them. They only decide what the UI shows; the
// panel still decides every request (S-01).

export type AdminGrants = Schemas["AccountAdminGrants"];

/** The first segment of every grants query key; the cache entry is per user. */
export const adminGrantsKey = "admin-grants";

/** The grants query of `userId`: never shared between users (logout clears the cache). */
export function adminGrantsQueryOptions(userId: string | undefined) {
  return queryOptions({
    queryKey: [adminGrantsKey, userId ?? ""] as const,
    queryFn: () => unwrap(api.GET("/api/client/account/admin-grants")),
    enabled: userId !== undefined,
    staleTime: 60_000,
  });
}

/**
 * Whether `grants` hold the admin permission `key` on the resources of
 * `nodeId`, or, without a node, on at least one node (a node-independent key
 * is only ever held everywhere, D4). Root holds everything.
 */
export function grantsHold(grants: AdminGrants, key: string, nodeId?: string): boolean {
  if (grants.root) return true;
  const grant = grants.grants.find((candidate) => candidate.permission === key);
  if (grant === undefined) return false;
  if (nodeId === undefined) return grant.scope.all || grant.scope.node_ids.length > 0;
  return grant.scope.all || grant.scope.node_ids.includes(nodeId);
}

/**
 * Every 403 of an admin call fetches the grants again, once: a refetch that
 * is already running is not restarted, and the grants route itself is not an
 * admin route, so a refusal never loops. The nav and the buttons then follow
 * the narrowed grants.
 */
export function installAdminGrantsRefresh(queryClient: QueryClient): () => void {
  let refresh: Promise<void> | undefined;
  let active = true;
  setAdminForbiddenHandler(() => {
    if (refresh !== undefined) return;
    const queries = queryClient.getQueryCache().findAll({ queryKey: [adminGrantsKey] });
    // Invalidation during an initial fetch joins that request, whose response
    // can predate the refusal. Wait for it before requesting the current grants.
    const initialFetches = queries
      .filter((query) => query.state.data === undefined && query.state.fetchStatus === "fetching")
      .map((query) => query.promise);
    refresh = Promise.allSettled(initialFetches)
      .then(async () => {
        if (!active) return;
        await Promise.all(
          queries.map((query) => {
            // Logout can remove this entry while its initial fetch is settling.
            if (queryClient.getQueryCache().get(query.queryHash) !== query) return undefined;
            return queryClient.invalidateQueries(
              { queryKey: query.queryKey, exact: true },
              { cancelRefetch: false },
            );
          }),
        );
      })
      .finally(() => {
        refresh = undefined;
      });
  });
  return () => {
    active = false;
    setAdminForbiddenHandler(undefined);
  };
}
