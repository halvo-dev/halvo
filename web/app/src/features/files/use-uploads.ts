import { useCallback, useEffect, useRef, useSyncExternalStore } from "react";
import type { FilesApi } from "@/features/files/files-api";
import {
  addUploads,
  getUploadSnapshot,
  onUploaded,
  resolveUploadConflict,
  subscribeUploads,
  type UploadSnapshot,
  type UploadSource,
} from "@/features/files/upload-store";

export {
  isUploadFinal,
  MAX_PARALLEL_UPLOADS,
  type UploadItem,
  type UploadSource,
  type UploadStatus,
} from "@/features/files/upload-store";

/** The app-level upload queue (TASK-0444), for the tray and the files page. */
export function useUploadSnapshot(): UploadSnapshot {
  return useSyncExternalStore(subscribeUploads, getUploadSnapshot, getUploadSnapshot);
}

/**
 * The files page's view of the queue (§ 7.4): queues uploads for the page's
 * server, refreshes the page after each upload to it, and shows the conflicts
 * of this server. The uploads live in the app-level store with their own
 * connection, so they keep running when the page closes.
 */
export function useUploads(api: FilesApi | undefined, onUploadedHere: () => void) {
  const { items } = useUploadSnapshot();
  const serverId = api?.serverId;
  const callback = useRef(onUploadedHere);
  callback.current = onUploadedHere;

  useEffect(
    () =>
      onUploaded((uploadedServer) => {
        if (uploadedServer === serverId) callback.current();
      }),
    [serverId],
  );

  const add = useCallback(
    async (sources: UploadSource[], dir: string): Promise<string[]> =>
      api === undefined ? [] : addUploads(api.serverId, sources, dir, api.capabilities.update),
    [api],
  );

  return {
    items: items.filter((item) => item.serverId === serverId),
    add,
    resolveConflict: resolveUploadConflict,
  };
}
