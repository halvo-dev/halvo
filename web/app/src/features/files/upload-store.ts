// TASK-0444: the upload queue lives at app level, so uploads keep running while
// the person moves around the server's pages; the tray (`components/upload-tray`)
// shows it. The transport rules stay those of SPEC-0003 § 7.4 and S-13: every
// request goes through a `FilesApi` whose tokens stay inside their
// `FilesTokenSource`. The queue opens its own connection per server
// (`upload-connection.ts`) and disposes it as soon as nothing of that server is
// prepared or sent any more; "Retry" and "Replace" open a fresh one.
//
// Lifetimes (review 2026-12-05):
// - `epoch` changes on sign-out (`resetUploads`) and on "cancel all": every
//   async continuation (folder creation, connecting, a request) checks it and
//   its item before it touches the queue, so nothing comes back afterwards.
// - A permission or session loss (403 from the node, a refused token, a token
//   renewal that failed for good) stops the server's whole queue at once.
import { DaemonError, isDaemonError } from "@/features/files/daemon";
import { errorCode } from "@/features/files/file-messages";
import { childPath, parentPath, pathSegments } from "@/features/files/paths";
import {
  connectForUploads,
  type UploadConnection,
  type UploadConnector,
} from "@/features/files/upload-connection";
import {
  publishUploads,
  registerUploadControls,
  type UploadSessionStatus,
} from "@/features/files/upload-session";
import { ApiError } from "@/lib/api";

/** At most this many uploads run at once per tab, across all servers (§ 7.4). */
export const MAX_PARALLEL_UPLOADS = 2;

export type UploadStatus = UploadSessionStatus;

export interface UploadItem {
  id: number;
  /** The files picked together share a batch (one question when leaving the server). */
  batch: number;
  serverId: string;
  /** The folder the upload started in (the target of "Show"). */
  dir: string;
  /** The target path in the server's files. */
  path: string;
  /** The name shown to the user (relative path for folder uploads). */
  label: string;
  size: number;
  loaded: number;
  status: UploadStatus;
  /** `replace` after the user chose "Replace" on `file_exists`. */
  mode: "create" | "replace";
  /** Whether the write token allows "Replace" on a conflict. */
  canReplace: boolean;
  /**
   * Folders (server paths, parents first) still to be created before this file
   * can be sent; kept until they exist, so "Retry" repeats them (review N2).
   */
  folders?: readonly string[];
  error?: string;
}

export interface UploadSource {
  file: File;
  /** `a/b/c.txt` for folder uploads (`webkitRelativePath`), else the file name. */
  relativePath: string;
}

export interface UploadSnapshot {
  items: readonly UploadItem[];
  /** `Date.now()` when the current run began (the first upload after an idle queue). */
  startedAt: number | undefined;
  /** Bytes already sent when the current run began (for the rate). */
  baseLoaded: number;
}

const FINAL: ReadonlySet<UploadStatus> = new Set(["done", "failed", "canceled", "skipped"]);
/** Statuses that need the server's connection now. */
const BUSY: ReadonlySet<UploadStatus> = new Set(["preparing", "queued", "uploading"]);

/** The error code of items stopped because the permission or session ended. */
export const NO_PERMISSION = "forbidden";

export function isUploadFinal(status: UploadStatus): boolean {
  return FINAL.has(status);
}

/** Still running or waiting for something (the person's choice included). */
export function isUploadActive(status: UploadStatus): boolean {
  return !FINAL.has(status);
}

type Listener = () => void;
type UploadedListener = (serverId: string, dir: string) => void;

interface Connection {
  promise: Promise<UploadConnection>;
  closed: boolean;
  /** Closes the connection now, also while its tokens are still being issued. */
  abort: AbortController;
}

let snapshot: UploadSnapshot = { items: [], startedAt: undefined, baseLoaded: 0 };
let nextId = 0;
let nextBatch = 0;
let epoch = 0;
let connector: UploadConnector = connectForUploads;
const listeners = new Set<Listener>();
const uploadedListeners = new Set<UploadedListener>();
const files = new Map<number, File>();
const controllers = new Map<number, AbortController>();
const connections = new Map<string, Connection>();

function emit(): void {
  for (const listener of listeners) listener();
}

function loadedOf(items: readonly UploadItem[]): number {
  return items.reduce((sum, item) => sum + item.loaded, 0);
}

function itemOf(id: number): UploadItem | undefined {
  return snapshot.items.find((item) => item.id === id);
}

function setItems(next: readonly UploadItem[]): void {
  let { startedAt, baseLoaded } = snapshot;
  const running = next.some((item) => item.status === "uploading");
  if (running && startedAt === undefined) {
    startedAt = Date.now();
    baseLoaded = loadedOf(next);
  } else if (!next.some((item) => isUploadActive(item.status))) {
    startedAt = undefined;
    baseLoaded = 0;
  }
  snapshot = { items: next, startedAt, baseLoaded };
  // Before emit: the shell's guard and tray see the same queue (TASK-0458).
  publishUploads(next.map(({ batch, serverId, status }) => ({ batch, serverId, status })));
  emit();
}

function patchItems(match: (item: UploadItem) => boolean, patch: Partial<UploadItem>): void {
  setItems(snapshot.items.map((item) => (match(item) ? { ...item, ...patch } : item)));
}

function update(id: number, patch: Partial<UploadItem>): void {
  patchItems((item) => item.id === id, patch);
}

/** A 403 of the node, or a token the panel refused (session or permission gone). */
function isPermissionLoss(error: unknown): boolean {
  if (error instanceof DaemonError) return error.status === 403;
  return error instanceof ApiError && [401, 403, 404].includes(error.status);
}

function closeConnection(serverId: string): void {
  const connection = connections.get(serverId);
  if (connection === undefined) return;
  connections.delete(serverId);
  connection.closed = true;
  connection.abort.abort();
  connection.promise.then(
    (open) => open.dispose(),
    () => undefined,
  );
}

/** Closes the connections of servers with nothing to prepare or send. */
function sweep(): void {
  for (const serverId of [...connections.keys()]) {
    const busy = snapshot.items.some((item) => item.serverId === serverId && BUSY.has(item.status));
    if (!busy) closeConnection(serverId);
  }
}

/** The server's connection, opened on first use. */
function connectionFor(serverId: string): Promise<UploadConnection> {
  const existing = connections.get(serverId);
  if (existing !== undefined) return existing.promise;
  const abort = new AbortController();
  const connection: Connection = {
    // `onLost` runs after the connection opened, so `connection` is set by then.
    promise: connector(
      serverId,
      (error) => {
        if (!connection.closed) loseServer(serverId, error);
      },
      abort.signal,
    ),
    closed: false,
    abort,
  };
  connections.set(serverId, connection);
  // A failed connect is not kept: the next attempt asks again.
  connection.promise.catch(() => {
    if (connections.get(serverId) === connection) connections.delete(serverId);
  });
  return connection.promise;
}

/**
 * The permission or session for a server ended: everything of it that waits
 * or runs stops at once (no next file starts), keeps its file for "Retry",
 * and the server's tokens are disposed.
 */
function loseServer(serverId: string, error: unknown): void {
  const code = isPermissionLoss(error) ? NO_PERMISSION : (errorCode(error) ?? NO_PERMISSION);
  const stopped = snapshot.items.filter(
    (item) => item.serverId === serverId && BUSY.has(item.status),
  );
  patchItems((item) => item.serverId === serverId && BUSY.has(item.status), {
    status: "failed",
    loaded: 0,
    error: code,
  });
  for (const item of stopped) {
    controllers.get(item.id)?.abort();
    controllers.delete(item.id);
  }
  closeConnection(serverId);
  pump();
}

function start(item: UploadItem): void {
  const file = files.get(item.id);
  if (file === undefined || controllers.has(item.id)) return;
  const controller = new AbortController();
  const startedIn = epoch;
  controllers.set(item.id, controller);
  update(item.id, { status: "uploading", loaded: 0 });
  // Only the request this call started may change the item afterwards.
  const current = () =>
    epoch === startedIn &&
    !controller.signal.aborted &&
    controllers.get(item.id) === controller &&
    itemOf(item.id)?.status === "uploading";
  connectionFor(item.serverId)
    .then(({ api }) => {
      if (!current()) throw new DOMException("The upload was canceled.", "AbortError");
      return api.writeContent({
        path: item.path,
        mode: item.mode,
        body: file,
        signal: controller.signal,
        onProgress: (loaded) => {
          if (current()) update(item.id, { loaded: Math.min(loaded, item.size) });
        },
      });
    })
    .then(() => {
      if (!current()) return;
      files.delete(item.id);
      update(item.id, { status: "done", loaded: item.size });
      for (const listener of uploadedListeners) listener(item.serverId, item.dir);
    })
    .catch((error: unknown) => {
      if (!current()) {
        if (controller.signal.aborted && itemOf(item.id)?.status === "uploading") {
          files.delete(item.id);
          update(item.id, { status: "canceled", loaded: 0 });
        }
        return;
      }
      if (isDaemonError(error, "file_exists") && item.mode === "create") {
        update(item.id, { status: "conflict", loaded: 0 });
      } else if (isPermissionLoss(error)) {
        loseServer(item.serverId, error);
      } else {
        // The file stays for "Retry".
        update(item.id, { status: "failed", loaded: 0, error: errorCode(error) ?? "network" });
      }
    })
    .finally(() => {
      if (controllers.get(item.id) === controller) controllers.delete(item.id);
      pump();
      sweep();
    });
}

/** Starts queued items in order while fewer than two run. */
function pump(): void {
  const running = snapshot.items.filter((item) => item.status === "uploading").length;
  const free = MAX_PARALLEL_UPLOADS - running;
  if (free <= 0) return;
  for (const item of snapshot.items
    .filter((candidate) => candidate.status === "queued")
    .slice(0, free)) {
    start(item);
  }
}

export function subscribeUploads(listener: Listener): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function getUploadSnapshot(): UploadSnapshot {
  return snapshot;
}

/** Called after each finished upload, e.g. to refresh the open folder. */
export function onUploaded(listener: UploadedListener): () => void {
  uploadedListeners.add(listener);
  return () => uploadedListeners.delete(listener);
}

/** Tests only: a fake connection instead of real files tokens. */
export function setUploadConnector(next: UploadConnector | undefined): void {
  connector = next ?? connectForUploads;
}

/** The parents of a relative path, outermost first ("a", "a/b" for "a/b/c.txt"). */
function parentsOf(relativePath: string): string[] {
  const parents: string[] = [];
  let parent = parentPath(relativePath);
  while (parent !== ".") {
    parents.unshift(parent);
    parent = parentPath(parent);
  }
  return parents;
}

function withoutFolders(item: UploadItem): UploadItem {
  const { folders: _folders, ...rest } = item;
  return rest;
}

/**
 * Creates `folders` (server paths, parents first) for the `preparing` items
 * `ids`, then queues them. Every step checks that the session and the items are
 * still the ones it started for. Returns the folders that could not be created.
 */
async function prepare(
  serverId: string,
  ids: ReadonlySet<number>,
  folders: readonly string[],
): Promise<string[]> {
  const preparedIn = epoch;
  /** Still this session, and the items were neither canceled nor stopped. */
  const stillPreparing = () =>
    epoch === preparedIn &&
    snapshot.items.some((item) => ids.has(item.id) && item.status === "preparing");
  const failed: string[] = [];
  try {
    const { api } = await connectionFor(serverId);
    for (const folder of folders) {
      if (!stillPreparing()) return failed;
      try {
        await api.createDirectory(folder);
      } catch (error) {
        if (isPermissionLoss(error)) throw error;
        if (!isDaemonError(error, "file_exists")) failed.push(folder);
      }
    }
  } catch (error) {
    if (!stillPreparing()) return failed;
    if (isPermissionLoss(error)) loseServer(serverId, error);
    else {
      // The folders stay on the items, so "Retry" creates them first.
      patchItems((item) => ids.has(item.id) && item.status === "preparing", {
        status: "failed",
        error: errorCode(error) ?? "network",
      });
      sweep();
    }
    return failed;
  }
  if (!stillPreparing()) return failed;
  setItems(
    snapshot.items.map((item) =>
      ids.has(item.id) && item.status === "preparing"
        ? { ...withoutFolders(item), status: "queued" }
        : item,
    ),
  );
  pump();
  return failed;
}

/**
 * Queues files for `dir` on a server; folders of folder uploads are created
 * first, in order. The items exist (as "preparing") before the first request,
 * so the tray, "cancel all", sign-out and the leave warning see them. Returns
 * the folders that could not be created.
 */
export async function addUploads(
  serverId: string,
  sources: readonly UploadSource[],
  dir: string,
  canReplace: boolean,
): Promise<string[]> {
  if (sources.length === 0) return [];
  const relative = new Set<string>();
  for (const source of sources)
    for (const parent of parentsOf(source.relativePath)) relative.add(parent);
  const ordered = [...relative].sort(
    (a, b) => pathSegments(a).length - pathSegments(b).length || (a < b ? -1 : 1),
  );
  nextBatch += 1;
  const batch = nextBatch;
  // A new upload acknowledges the finished ones of the last run (the tray shows the new run).
  const kept = snapshot.items.some((item) => isUploadActive(item.status))
    ? snapshot.items
    : snapshot.items.filter((item) => item.status === "failed" || item.status === "conflict");
  const queued: UploadItem[] = sources.map((source) => {
    nextId += 1;
    files.set(nextId, source.file);
    const folders = parentsOf(source.relativePath).map((folder) => childPath(dir, folder));
    const item: UploadItem = {
      id: nextId,
      batch,
      serverId,
      dir,
      path: childPath(dir, source.relativePath),
      label: source.relativePath,
      size: source.file.size,
      loaded: 0,
      status: folders.length > 0 ? "preparing" : "queued",
      mode: "create",
      canReplace,
    };
    return folders.length > 0 ? { ...item, folders } : item;
  });
  setItems([...kept, ...queued]);
  pump();
  if (ordered.length === 0) return [];
  const preparing = new Set(
    queued.filter((item) => item.status === "preparing").map((item) => item.id),
  );
  const failed = new Set(
    await prepare(
      serverId,
      preparing,
      ordered.map((folder) => childPath(dir, folder)),
    ),
  );
  return ordered.filter((folder) => failed.has(childPath(dir, folder)));
}

export function cancelUpload(id: number): void {
  const item = itemOf(id);
  if (item === undefined || item.status === "done" || item.status === "skipped") return;
  const controller = controllers.get(id);
  controllers.delete(id);
  files.delete(id);
  update(id, { status: "canceled", loaded: 0 });
  controller?.abort();
  pump();
  sweep();
}

/**
 * Cancels everything that has not finished, folder preparation included;
 * failed items are dropped too (no retry left). Nothing started before comes back.
 */
export function cancelAllUploads(): void {
  epoch += 1;
  const open = snapshot.items.filter(
    (item) => isUploadActive(item.status) || item.status === "failed",
  );
  for (const item of open) files.delete(item.id);
  patchItems((item) => isUploadActive(item.status) || item.status === "failed", {
    status: "canceled",
    loaded: 0,
  });
  for (const item of open) {
    controllers.get(item.id)?.abort();
    controllers.delete(item.id);
  }
  sweep();
}

/** Cancels the open items of one batch (the person left the server and chose so). */
export function cancelUploadBatch(batch: number): void {
  for (const item of snapshot.items) {
    if (item.batch === batch && (isUploadActive(item.status) || item.status === "failed")) {
      cancelUpload(item.id);
    }
  }
}

/** Uploads a failed file again, over a fresh connection if the old one is closed. */
export function retryUpload(id: number): void {
  const item = itemOf(id);
  if (item?.status !== "failed" || !files.has(id)) return;
  const { error: _error, ...rest } = item;
  const folders = item.folders ?? [];
  // A file whose folders were never created gets them first (review N2).
  setItems(
    snapshot.items.map((candidate) =>
      candidate.id === id
        ? { ...rest, status: folders.length > 0 ? "preparing" : "queued", loaded: 0 }
        : candidate,
    ),
  );
  if (folders.length > 0) void prepare(item.serverId, new Set([id]), folders);
  else pump();
}

export function resolveUploadConflict(id: number, choice: "replace" | "skip"): void {
  if (itemOf(id)?.status !== "conflict") return;
  if (choice === "skip") files.delete(id);
  update(id, choice === "replace" ? { status: "queued", mode: "replace" } : { status: "skipped" });
  pump();
  sweep();
}

/** Removes the finished items (the person acknowledged them). */
export function clearFinishedUploads(): void {
  for (const item of snapshot.items) if (isUploadFinal(item.status)) files.delete(item.id);
  setItems(snapshot.items.filter((item) => !isUploadFinal(item.status)));
  sweep();
}

/**
 * Ends every upload and forgets the queue: the signed-in area closed (sign-out,
 * expired session), so nothing keeps running without a visible tray and nothing
 * of this session comes back in the next one.
 */
export function resetUploads(): void {
  epoch += 1;
  const running = [...controllers.values()];
  controllers.clear();
  files.clear();
  for (const serverId of [...connections.keys()]) closeConnection(serverId);
  snapshot = { items: [], startedAt: undefined, baseLoaded: 0 };
  for (const controller of running) controller.abort();
  publishUploads([]);
  emit();
}

// TASK-0458: the shell's static guard cancels and resets through the session,
// so sign-out and "cancel uploads" never wait for the lazily loaded tray.
registerUploadControls({ reset: resetUploads, cancelBatch: cancelUploadBatch });

/**
 * Seconds left for the active items at the run's average rate, or undefined
 * while there is too little to go by (under two seconds or no bytes yet).
 */
export function estimateSecondsLeft(state: UploadSnapshot, now: number): number | undefined {
  if (state.startedAt === undefined) return undefined;
  const elapsed = (now - state.startedAt) / 1000;
  const active = state.items.filter((item) => isUploadActive(item.status));
  const sent = loadedOf(state.items) - state.baseLoaded;
  if (elapsed < 2 || sent <= 0 || active.length === 0) return undefined;
  const left = active.reduce((sum, item) => sum + Math.max(item.size - item.loaded, 0), 0);
  return left / (sent / elapsed);
}
