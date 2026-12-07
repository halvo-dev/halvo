import { queryOptions } from "@tanstack/react-query";
import type { FilesApi } from "@/features/files/files-api";

export const filesKeys = {
  all: (serverId: string) => ["files", serverId] as const,
  entries: (serverId: string, path: string) =>
    [...filesKeys.all(serverId), "entries", path] as const,
  operations: (serverId: string) => [...filesKeys.all(serverId), "operations"] as const,
  operation: (serverId: string, id: string) =>
    [...filesKeys.all(serverId), "operation", id] as const,
};

/** One directory listing. The query key and data hold no token (S-13). */
export function entriesQueryOptions(api: FilesApi | undefined, serverId: string, path: string) {
  return queryOptions({
    queryKey: filesKeys.entries(serverId, path),
    queryFn: ({ signal }) =>
      api !== undefined ? api.list(path, signal) : Promise.reject(new Error("no files api")),
    enabled: api !== undefined,
    staleTime: 0,
    retry: false,
  });
}
