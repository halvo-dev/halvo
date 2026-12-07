import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useCallback } from "react";
import { serverKeys } from "@/features/servers/server-queries";
import { setServerForbiddenHandler } from "@/lib/api";

/**
 * Refetches the server and the server list, so `effective_permissions` (D43)
 * reflect the current grants and revoked actions disappear at once. Works for
 * an offline server too, which is not polled.
 */
export function refreshServerAccess(queryClient: QueryClient, serverId: string): Promise<void> {
  return Promise.all([
    queryClient.invalidateQueries({ queryKey: serverKeys.detail(serverId) }),
    queryClient.invalidateQueries({ queryKey: serverKeys.list() }),
  ]).then(() => undefined);
}

/** Every 403 of a server-scoped client call refreshes that server's permissions (D43). */
export function installServerAccessRefresh(queryClient: QueryClient): () => void {
  setServerForbiddenHandler((serverId) => void refreshServerAccess(queryClient, serverId));
  return () => setServerForbiddenHandler(undefined);
}

/** The same refresh for signals outside HTTP, such as a revoked console session. */
export function useRefreshServerAccess(): (serverId: string) => void {
  const queryClient = useQueryClient();
  return useCallback(
    (serverId: string) => void refreshServerAccess(queryClient, serverId),
    [queryClient],
  );
}
