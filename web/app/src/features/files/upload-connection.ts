// TASK-0444: the upload queue's own File API connection per server. It lives
// exactly as long as the queue has something to prepare or send for that
// server (not as long as a page): the store disposes it when the server's
// queue is idle and asks for a fresh one on "Retry" or "Replace". Tokens stay
// inside the two `FilesTokenSource`s (S-13).
import { FilesApi } from "@/features/files/files-api";
import { FilesTokenSource } from "@/features/files/files-token";
import { fetchToken } from "@/features/files/use-files-api";

export interface UploadConnection {
  api: FilesApi;
  dispose: () => void;
}

/**
 * Opens a connection; `onLost` is called once when a token's renewal failed
 * for good (session gone, permission withdrawn, server gone). Aborting
 * `signal` disposes the token sources at once, even while the first tokens are
 * still being issued: a token that arrives later finds a disposed source and
 * schedules no renewal (review N1).
 */
export type UploadConnector = (
  serverId: string,
  onLost: (error: unknown) => void,
  signal?: AbortSignal,
) => Promise<UploadConnection>;

export const connectForUploads: UploadConnector = async (serverId, onLost, signal) => {
  let ready = false;
  let lost = false;
  const onChange = (info: unknown, error?: unknown) => {
    if (!ready || info !== undefined || lost) return;
    lost = true;
    onLost(error ?? new Error("files token lost"));
  };
  const read = new FilesTokenSource({ access: "read", fetchToken: fetchToken(serverId), onChange });
  const write = new FilesTokenSource({
    access: "write",
    fetchToken: fetchToken(serverId),
    onChange,
  });
  const dispose = () => {
    read.dispose();
    write.dispose();
  };
  const canceled = () => new DOMException("The upload connection was closed.", "AbortError");
  // A function, so TypeScript does not narrow the flag across the awaits below.
  const aborted = () => signal?.aborted === true;
  if (aborted()) {
    dispose();
    throw canceled();
  }
  signal?.addEventListener("abort", dispose, { once: true });
  try {
    await Promise.all([read.renew(), write.renew()]);
  } catch (error) {
    dispose();
    throw aborted() ? canceled() : error;
  }
  if (aborted()) {
    dispose();
    throw canceled();
  }
  ready = true;
  return {
    api: new FilesApi(serverId, read, write, () => fetchToken(serverId)("read")),
    dispose,
  };
};
