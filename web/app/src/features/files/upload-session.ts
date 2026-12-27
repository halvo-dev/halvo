// TASK-0458 (review 0458 B1/B2): what the signed-in shell must know about the
// upload queue without loading it. The store (`upload-store.ts`, loaded with
// the files page) publishes its items here and registers its controls; the
// shell's static `UploadGuard` reads them for the leave question, the
// `beforeunload` warning and the sign-out reset. Safety never waits for the
// lazily loaded tray. This module imports nothing, so it stays in the shell.

export type UploadSessionStatus =
  | "preparing"
  | "queued"
  | "uploading"
  | "conflict"
  | "done"
  | "failed"
  | "canceled"
  | "skipped";

/** The part of an upload item the shell needs. */
export interface SessionUpload {
  batch: number;
  serverId: string;
  status: UploadSessionStatus;
}

interface UploadControls {
  /** Ends every upload and forgets the queue (sign-out, expired session). */
  reset: () => void;
  /** Cancels the open items of one batch (the person left the server and chose so). */
  cancelBatch: (batch: number) => void;
}

const FINAL: ReadonlySet<UploadSessionStatus> = new Set(["done", "failed", "canceled", "skipped"]);
/** Waiting or running, the person's choice in a conflict included. */
const PENDING: ReadonlySet<UploadSessionStatus> = new Set([
  "preparing",
  "queued",
  "uploading",
  "conflict",
]);

type Listener = () => void;

let items: readonly SessionUpload[] = [];
let trayWanted = false;
let controls: UploadControls | undefined;
const listeners = new Set<Listener>();

/** Still running or waiting for something (the person's choice included). */
export function isSessionUploadActive(status: UploadSessionStatus): boolean {
  return !FINAL.has(status);
}

/** Called by the store on every change of its queue. */
export function publishUploads(next: readonly SessionUpload[]): void {
  items = next;
  if (next.length > 0) trayWanted = true;
  for (const listener of listeners) listener();
}

/** Called once by the store when it loads. */
export function registerUploadControls(next: UploadControls): void {
  controls = next;
}

export function sessionUploads(): readonly SessionUpload[] {
  return items;
}

/**
 * True from the first upload of the tab on: the tray is wanted. It stays true
 * (the mounted tray renders nothing while the queue is empty); whether uploads
 * run now is `sessionUploads()`.
 */
export function trayRequested(): boolean {
  return trayWanted;
}

export function subscribeUploadSession(listener: Listener): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** The server a panel path belongs to, if it is one of a server's pages. */
export function serverOfPath(pathname: string): string | undefined {
  return /^\/servers\/([^/]+)/.exec(pathname)?.[1];
}

/** Uploads of other servers than `to`'s that run without a "keep uploading" yet. */
export function uploadsLeftBehind<T extends SessionUpload>(
  pending: readonly T[],
  kept: ReadonlySet<number>,
  to: string,
): T[] {
  if (to === "/login" || to.startsWith("/login/")) return [];
  const target = serverOfPath(to);
  return pending.filter(
    (item) => PENDING.has(item.status) && !kept.has(item.batch) && item.serverId !== target,
  );
}

export function cancelSessionBatch(batch: number): void {
  controls?.cancelBatch(batch);
}

/**
 * TASK-0588 (AC-02): every key of the kept drafts of new files (file-drafts.ts)
 * starts with it, so closing the signed-in area finds them all. It lives here
 * because the shell loads this module and never the file manager.
 */
export const DRAFT_KEY_PREFIX = "halvo.files.drafts.";

/** Removes the kept drafts of every account from this browser. */
export function clearFileDrafts(): void {
  try {
    const storage = window.localStorage;
    const keys: string[] = [];
    for (let index = 0; index < storage.length; index += 1) {
      const key = storage.key(index);
      if (key?.startsWith(DRAFT_KEY_PREFIX) === true) keys.push(key);
    }
    for (const key of keys) storage.removeItem(key);
  } catch {
    // Storage blocked: nothing was stored either.
  }
}

/** The signed-in area closed: nothing keeps running unseen, no file text stays behind. */
export function endUploadSession(): void {
  controls?.reset();
  clearFileDrafts();
}

/** Tests only: forget everything between cases. */
export function resetUploadSessionForTests(): void {
  items = [];
  trayWanted = false;
  controls = undefined;
  for (const listener of listeners) listener();
}
