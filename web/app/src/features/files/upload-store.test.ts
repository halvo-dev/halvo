// TASK-0444 review 2026-12-05 (B1–B3): the queue's lifetimes, with a fake
// connection whose requests the test settles by hand.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { DaemonError } from "@/features/files/daemon";
import type { FilesApi } from "@/features/files/files-api";
import { FilesTokenSource } from "@/features/files/files-token";
import { connectForUploads } from "@/features/files/upload-connection";
import { sessionUploads, trayRequested } from "@/features/files/upload-session";
import {
  addUploads,
  cancelAllUploads,
  cancelUpload,
  getUploadSnapshot,
  NO_PERMISSION,
  resetUploads,
  retryUpload,
  setUploadConnector,
} from "@/features/files/upload-store";
import { makeFilesToken } from "@/mocks/fixtures";
import { json, onPost } from "@/mocks/http";
import { server } from "@/test/msw";

interface Pending {
  path: string;
  signal: AbortSignal | undefined;
  resolve: () => void;
  reject: (error: unknown) => void;
}

function deferred(path: string, signal?: AbortSignal) {
  let resolve!: () => void;
  let reject!: (error: unknown) => void;
  const promise = new Promise<void>((ok, fail) => {
    resolve = ok;
    reject = fail;
  });
  signal?.addEventListener("abort", () =>
    reject(new DOMException("The upload was canceled.", "AbortError")),
  );
  return { promise, pending: { path, signal, resolve, reject } satisfies Pending };
}

function fakeNode() {
  const state = {
    connects: 0,
    disposed: 0,
    dirs: [] as Pending[],
    writes: [] as Pending[],
    lose: (_error: unknown): void => undefined,
    signals: [] as (AbortSignal | undefined)[],
    /** Fails the next connect with this error once. */
    failNext: undefined as unknown,
  };
  setUploadConnector(async (serverId, onLost, signal) => {
    state.connects += 1;
    state.signals.push(signal);
    if (state.failNext !== undefined) {
      const error = state.failNext;
      state.failNext = undefined;
      throw error;
    }
    state.lose = onLost;
    const api = {
      serverId,
      createDirectory(path: string) {
        const { promise, pending } = deferred(path);
        state.dirs.push(pending);
        return promise;
      },
      writeContent(request: { path: string; signal?: AbortSignal }) {
        const { promise, pending } = deferred(request.path, request.signal);
        state.writes.push(pending);
        return promise;
      },
    } as unknown as FilesApi;
    return { api, dispose: () => (state.disposed += 1) };
  });
  return state;
}

const flush = () => new Promise((resolve) => setTimeout(resolve, 0));
const source = (relativePath: string) => ({ file: new File(["x"], relativePath), relativePath });
const statuses = () => getUploadSnapshot().items.map((item) => item.status);
const forbidden = () => new DaemonError(403, { code: "forbidden" } as never);

beforeEach(() => resetUploads());
afterEach(() => {
  resetUploads();
  setUploadConnector(undefined);
});

describe("the shell's upload session (TASK-0458)", () => {
  it("publishes the first queued item before any request, and the reset clears it", async () => {
    const node = fakeNode();
    const added = addUploads("srv_a", [source("pack/a.txt")], ".", true);
    expect(trayRequested()).toBe(true);
    expect(sessionUploads()).toEqual([
      { batch: expect.any(Number), serverId: "srv_a", status: "preparing" },
    ]);
    await flush();
    resetUploads();
    expect(sessionUploads()).toEqual([]);
    node.dirs[0]?.resolve();
    await added;
  });
});

describe("folder preparation (B1)", () => {
  // Task: TASK-0444 AC-02
  it("does not bring a signed-out user's files back when a folder request settles late", async () => {
    const node = fakeNode();
    const added = addUploads("srv_a", [source("pack/a.txt")], ".", true);
    await flush();
    expect(statuses()).toEqual(["preparing"]);
    expect(node.dirs.map((dir) => dir.path)).toEqual(["pack"]);

    resetUploads(); // sign-out
    node.dirs[0]?.resolve();
    await added;
    await flush();
    expect(getUploadSnapshot().items).toEqual([]);
    expect(node.writes).toEqual([]);
    expect(node.disposed).toBe(1);
  });

  // Task: TASK-0444 AC-01
  it("cancel all also stops a batch whose folders are still being created", async () => {
    const node = fakeNode();
    const added = addUploads("srv_a", [source("pack/a.txt"), source("pack/b.txt")], ".", true);
    await flush();
    cancelAllUploads();
    node.dirs[0]?.resolve();
    await added;
    await flush();
    expect(statuses()).toEqual(["canceled", "canceled"]);
    expect(node.writes).toEqual([]);
  });

  // Task: TASK-0444 AC-01
  it("keeps its own connection while preparing and closes it after the last upload", async () => {
    const node = fakeNode();
    const added = addUploads("srv_a", [source("pack/a.txt")], ".", true);
    await flush();
    expect(node.disposed).toBe(0);
    node.dirs[0]?.resolve();
    await added;
    await flush();
    expect(statuses()).toEqual(["uploading"]);
    node.writes[0]?.resolve();
    await flush();
    expect(statuses()).toEqual(["done"]);
    expect(node.disposed).toBe(1);
  });
});

describe("permission loss (B2)", () => {
  // Task: TASK-0444 AC-02
  it("a 403 stops the server's running sibling and every queued file", async () => {
    const node = fakeNode();
    await addUploads("srv_a", [source("a"), source("b"), source("c")], ".", true);
    await flush();
    expect(node.writes.map((write) => write.path)).toEqual(["a", "b"]);

    node.writes[0]?.reject(forbidden());
    await flush();
    expect(node.writes).toHaveLength(2);
    expect(node.writes[1]?.signal?.aborted).toBe(true);
    expect(getUploadSnapshot().items.map((item) => [item.status, item.error])).toEqual([
      ["failed", NO_PERMISSION],
      ["failed", NO_PERMISSION],
      ["failed", NO_PERMISSION],
    ]);
    expect(node.disposed).toBe(1);
  });

  // Task: TASK-0444 AC-02
  it("a token renewal that failed for good stops the queue too, other servers go on", async () => {
    const node = fakeNode();
    await addUploads("srv_a", [source("a")], ".", true);
    await flush();
    const loseA = node.lose;
    await addUploads("srv_b", [source("b")], ".", true);
    await flush();
    expect(node.writes).toHaveLength(2);

    loseA(forbidden());
    await flush();
    expect(statuses()).toEqual(["failed", "uploading"]);
    expect(node.writes[0]?.signal?.aborted).toBe(true);
    expect(node.writes[1]?.signal?.aborted).toBe(false);
    expect(node.disposed).toBe(1);
  });
});

describe("token lifetime (B3)", () => {
  // Task: TASK-0444 AC-02
  it("a failed upload closes the idle connection; Retry opens a fresh one", async () => {
    const node = fakeNode();
    await addUploads("srv_a", [source("a")], ".", true);
    await flush();
    node.writes[0]?.reject(new TypeError("The upload failed."));
    await flush();
    expect(statuses()).toEqual(["failed"]);
    expect(node.disposed).toBe(1);

    const id = getUploadSnapshot().items[0]?.id ?? -1;
    retryUpload(id);
    await flush();
    expect(node.connects).toBe(2);
    node.writes[1]?.resolve();
    await flush();
    expect(statuses()).toEqual(["done"]);
    expect(node.disposed).toBe(2);
  });
});

describe("connection setup (review N1)", () => {
  // Task: TASK-0444 AC-02
  it("sign-out, cancel all and the last cancel close a connection that is still opening", async () => {
    const node = fakeNode();
    await addUploads("srv_a", [source("a")], ".", true);
    expect(node.signals[0]?.aborted).toBe(false);
    resetUploads();
    expect(node.signals[0]?.aborted).toBe(true);

    await addUploads("srv_a", [source("b")], ".", true);
    cancelAllUploads();
    expect(node.signals[1]?.aborted).toBe(true);

    await addUploads("srv_a", [source("c")], ".", true);
    cancelUpload(getUploadSnapshot().items.at(-1)?.id ?? -1);
    expect(node.signals[2]?.aborted).toBe(true);
  });

  // Task: TASK-0444 AC-02
  it.each(["read", "write"] as const)(
    "a source whose %s token arrived is disposed at once, and the late one renews nothing",
    async (first) => {
      vi.useFakeTimers();
      const dispose = vi.spyOn(FilesTokenSource.prototype, "dispose");
      const requests: string[] = [];
      let late: (() => void) | undefined;
      server.use(
        onPost("/api/client/servers/{server_id}/files-token", async ({ request }) => {
          const { access } = await request.json();
          requests.push(access);
          const answer = json(makeFilesToken({ access }));
          if (access === first) return answer;
          await new Promise<void>((resolve) => {
            late = resolve;
          });
          return answer;
        }),
      );
      try {
        const abort = new AbortController();
        const opened = connectForUploads("srv_a", () => undefined, abort.signal);
        await vi.waitFor(() => expect(late).toBeDefined());
        abort.abort(); // sign-out while the second token is still on its way
        expect(dispose).toHaveBeenCalledTimes(2);
        late?.();
        await expect(opened).rejects.toThrow("closed");
        // No renewal timer survives: nothing asks for a token later.
        await vi.advanceTimersByTimeAsync(60 * 60 * 1000);
        expect(requests.sort()).toEqual(["read", "write"]);
      } finally {
        dispose.mockRestore();
        vi.useRealTimers();
      }
    },
  );
});

describe("Retry after a failed preparation (review N2)", () => {
  // Task: TASK-0444 AC-01
  it("creates the missing folders first, then sends the file", async () => {
    const node = fakeNode();
    node.failNext = new TypeError("Failed to fetch");
    await addUploads("srv_a", [source("pack/sub/a.txt")], "world", true);
    await flush();
    expect(statuses()).toEqual(["failed"]);
    expect(node.dirs).toEqual([]);

    retryUpload(getUploadSnapshot().items[0]?.id ?? -1);
    await flush();
    expect(statuses()).toEqual(["preparing"]);
    expect(node.dirs.map((dir) => dir.path)).toEqual(["world/pack"]);
    node.dirs[0]?.resolve();
    await flush();
    node.dirs[1]?.resolve();
    await flush();
    expect(node.dirs.map((dir) => dir.path)).toEqual(["world/pack", "world/pack/sub"]);
    expect(node.writes.map((write) => write.path)).toEqual(["world/pack/sub/a.txt"]);
    node.writes[0]?.resolve();
    await flush();
    expect(statuses()).toEqual(["done"]);
  });

  // Task: TASK-0444 AC-01
  it("cancel all stops a retried preparation", async () => {
    const node = fakeNode();
    node.failNext = new TypeError("Failed to fetch");
    await addUploads("srv_a", [source("pack/a.txt")], ".", true);
    await flush();
    retryUpload(getUploadSnapshot().items[0]?.id ?? -1);
    await flush();
    cancelAllUploads();
    node.dirs[0]?.resolve();
    await flush();
    expect(statuses()).toEqual(["canceled"]);
    expect(node.writes).toEqual([]);
  });
});
