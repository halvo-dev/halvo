import { useQueries, useQuery } from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useState } from "react";
import { FINAL_OPERATION_STATES, type FileOperation } from "@/features/files/daemon";
import type { FilesApi } from "@/features/files/files-api";
import { filesKeys } from "@/features/files/files-queries";

/** Progress rows poll `GET /operations/{id}` this often until the operation is final (§ 7.7). */
export const OPERATION_POLL_MS = 2_000;

export function isOperationFinal(operation: FileOperation): boolean {
  return FINAL_OPERATION_STATES.has(operation.state);
}

/**
 * The compress and extract operations of the files page: the ones still open
 * when the page loaded plus the ones started here, each polled every 2 s until
 * it is final. `onSucceeded` runs once per operation that succeeds.
 */
export function useOperations(api: FilesApi | undefined, onSucceeded: () => void) {
  const enabled = api?.capabilities.operations === true;
  const serverId = api?.serverId ?? "";
  const [started, setStarted] = useState<FileOperation[]>([]);
  // The archive an extraction reads: the daemon does not report it, and a failed
  // one must still name its file (TASK-0588). Known only for operations started here.
  const [sources, setSources] = useState<Readonly<Record<string, string>>>({});
  const [dismissed, setDismissed] = useState<ReadonlySet<string>>(new Set());

  const initial = useQuery({
    queryKey: filesKeys.operations(serverId),
    queryFn: () => (api !== undefined ? api.operations() : Promise.resolve([])),
    enabled,
    staleTime: Number.POSITIVE_INFINITY,
    retry: false,
  });

  const ids: string[] = [];
  for (const operation of [
    ...started,
    ...(initial.data ?? []).filter((op) => !isOperationFinal(op)),
  ]) {
    if (!ids.includes(operation.id) && !dismissed.has(operation.id)) ids.push(operation.id);
  }
  const seeds = new Map([...(initial.data ?? []), ...started].map((op) => [op.id, op]));

  const results = useQueries({
    queries: ids.map((id) => ({
      queryKey: filesKeys.operation(serverId, id),
      queryFn: () => (api !== undefined ? api.operation(id) : Promise.reject(new Error("no api"))),
      enabled,
      ...(seeds.get(id) !== undefined ? { initialData: seeds.get(id) } : {}),
      // The seed is shown at once; the first poll follows after the interval.
      initialDataUpdatedAt: Date.now(),
      staleTime: OPERATION_POLL_MS,
      refetchInterval: (query: { state: { data: FileOperation | undefined } }) =>
        query.state.data !== undefined && isOperationFinal(query.state.data)
          ? false
          : OPERATION_POLL_MS,
      retry: false,
    })),
  });

  const operations = results
    .map((result) => result.data)
    .filter((operation): operation is FileOperation => operation !== undefined);

  const succeeded = useRef(new Set<string>());
  const onSucceededRef = useRef(onSucceeded);
  onSucceededRef.current = onSucceeded;
  const succeededIds = operations.filter((op) => op.state === "succeeded").map((op) => op.id);
  useEffect(() => {
    let changed = false;
    for (const id of succeededIds) {
      if (!succeeded.current.has(id)) {
        succeeded.current.add(id);
        changed = true;
      }
    }
    if (changed) onSucceededRef.current();
  });

  const track = useCallback((operation: FileOperation, source?: string) => {
    setStarted((current) => [operation, ...current]);
    if (source !== undefined) {
      setSources((current) => ({ ...current, [operation.id]: source }));
    }
  }, []);

  const dismiss = useCallback((id: string) => {
    setDismissed((current) => new Set([...current, id]));
  }, []);

  return {
    operations,
    sources,
    errors: results.filter((result) => result.isError).map((result) => result.error),
    track,
    dismiss,
  };
}
