// Queries of the SPEC-0011 transfer operations (TASK-0109). Transfers carry no
// secret, so they use the shared query cache; non-terminal ones are polled.
import { infiniteQueryOptions, queryOptions } from "@tanstack/react-query";
import {
  isTerminal,
  TRANSFER_POLL_MS,
  type Transfer,
  type TransferBatch,
  type TransferState,
} from "@/features/transfers/transfer-model";
import { api, isApiError, unwrap } from "@/lib/api";

export const TRANSFER_PAGE_SIZE = 50;

export type TransferListFilter = "active" | "all" | TransferState;

export const transferKeys = {
  all: ["transfers"] as const,
  server: (serverId: string) => [...transferKeys.all, "server", serverId] as const,
  list: (filter: TransferListFilter, nodeId: string) =>
    [...transferKeys.all, "list", filter, nodeId] as const,
  batch: (batchId: string) => [...transferKeys.all, "batch", batchId] as const,
};

/**
 * `GET /api/application/servers/{id}/transfer`: the non-terminal transfer or
 * the latest one; `null` when the server was never transferred (404).
 */
export function serverTransferQueryOptions(serverId: string) {
  return queryOptions({
    queryKey: transferKeys.server(serverId),
    queryFn: async (): Promise<Transfer | null> => {
      try {
        return await unwrap(
          api.GET("/api/application/servers/{server_id}/transfer", {
            params: { path: { server_id: serverId } },
          }),
        );
      } catch (error) {
        if (isApiError(error, "not_found")) return null;
        throw error;
      }
    },
    refetchInterval: (query) => {
      const data = query.state.data;
      return data !== undefined && data !== null && !isTerminal(data.state)
        ? TRANSFER_POLL_MS
        : false;
    },
    retry: false,
  });
}

/** `GET /api/application/transfers`, newest first. */
export function transferListQueryOptions(filter: TransferListFilter, nodeId: string) {
  return infiniteQueryOptions({
    queryKey: transferKeys.list(filter, nodeId),
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/api/application/transfers", {
          params: {
            query: {
              limit: TRANSFER_PAGE_SIZE,
              ...(filter !== "all" ? { state: filter } : {}),
              ...(nodeId !== "" ? { node_id: nodeId } : {}),
              ...(pageParam !== undefined ? { cursor: pageParam } : {}),
            },
          },
        }),
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (page) => page.next_cursor ?? undefined,
    // Follow running transfers while any listed one is not terminal.
    refetchInterval: (query) =>
      query.state.data?.pages.some((page) =>
        page.data.some((transfer) => !isTerminal(transfer.state)),
      ) === true
        ? TRANSFER_POLL_MS
        : false,
    retry: false,
  });
}

function batchRunning(batch: TransferBatch): boolean {
  return batch.summary.pending + batch.summary.active > 0;
}

/** `GET /api/application/transfers/batches/{id}`, polled while transfers run. */
export function transferBatchQueryOptions(batchId: string) {
  return queryOptions({
    queryKey: transferKeys.batch(batchId),
    queryFn: () =>
      unwrap(
        api.GET("/api/application/transfers/batches/{batch_id}", {
          params: { path: { batch_id: batchId } },
        }),
      ),
    refetchInterval: (query) =>
      query.state.data !== undefined && batchRunning(query.state.data) ? TRANSFER_POLL_MS : false,
    retry: false,
  });
}
