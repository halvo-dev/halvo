// TASK-0588 (AC-02): the text of a new file that was never saved survives a
// reload or a crashed tab. It lives in this browser's local storage, one key
// per account and one entry per server and file, and is bounded in size, number
// and age. Saving, discarding, deleting the file and signing out remove it
// (draft-session.ts). Files whose name suggests a secret are never stored.
import { DRAFT_KEY_PREFIX, isDraftExpired } from "@/features/files/draft-session";
import { baseName, isWithin } from "@/features/files/paths";

/** The longest text that is kept, in UTF-16 units (at most 512 KiB of storage). */
export const MAX_DRAFT_LENGTH = 256 * 1024;
/** Drafts kept per account; the one changed longest ago goes first. */
export const MAX_DRAFTS = 5;

export interface FileDraft {
  serverId: string;
  path: string;
  text: string;
  /** When the text was last kept (ms since the epoch). */
  at: number;
}

/**
 * What became of a text that should be kept. `offer_open`: an older draft waits
 * for the person's decision; `signed_out`: the session it belongs to is over.
 */
export type DraftOutcome =
  | "stored"
  | "secret"
  | "too_large"
  | "unavailable"
  | "offer_open"
  | "signed_out";

// Base names (lower case). Whatever follows the name or extension counts too, so
// a copy (server.key.bak, .env.local, auth.json~) is as secret as the original.
const SECRET_NAMES =
  /^(?:.*\.env|\.htpasswd|\.my\.cnf|\.netrc|\.npmrc|\.pgpass|\.pypirc|auth\.json|id_(?:dsa|ecdsa|ed25519|rsa).*|(?:.*[-_. ])?key)(?:[.~].*)?$/;
const SECRET_EXTENSIONS =
  /\.(?:gpg|jks|kdbx|key|keystore|keytab|ovpn|p12|p8|pem|pfx|ppk|pwd|secret)(?:[.~].*)?$/;
/** "encryptionKey.txt", but not "monkey.txt": the capital letter tells the word. */
const SECRET_CAMEL_CASE = /[a-z0-9]Key(?:[.~].*)?$/;
const SECRET_FOLDERS = /(?:^|\/)\.(?:aws|gnupg|ssh)\//;
const SECRET_WORDS =
  /secret|secring|passw|passphrase|credential|token|api[-_.]?key|priv(?:ate)?[-_.]?key|(?<![a-z])(?:jwt|pass|pwd)(?![a-z])/;

/** Whether the path suggests that the file holds a secret (Velocity's forwarding.secret, .env, keys). */
export function isLikelySecret(path: string): boolean {
  const lower = path.toLowerCase();
  const name = baseName(lower);
  return (
    SECRET_NAMES.test(name) ||
    SECRET_EXTENSIONS.test(name) ||
    SECRET_CAMEL_CASE.test(baseName(path)) ||
    SECRET_FOLDERS.test(lower) ||
    SECRET_WORDS.test(lower)
  );
}

function storageKey(userId: string): string {
  return `${DRAFT_KEY_PREFIX}${userId}`;
}

function isDraft(value: unknown): value is FileDraft {
  if (typeof value !== "object" || value === null) return false;
  const { serverId, path, text, at } = value as Record<keyof FileDraft, unknown>;
  return (
    typeof serverId === "string" &&
    typeof path === "string" &&
    typeof text === "string" &&
    text !== "" &&
    text.length <= MAX_DRAFT_LENGTH &&
    typeof at === "number"
  );
}

/** The account's drafts, newest first; malformed, expired and future ones are left out. */
function read(userId: string, now: number): FileDraft[] {
  try {
    const parsed: unknown = JSON.parse(window.localStorage.getItem(storageKey(userId)) ?? "[]");
    if (!Array.isArray(parsed)) return [];
    return parsed
      .filter(isDraft)
      .filter((draft) => !isDraftExpired(draft.at, now))
      .sort((a, b) => b.at - a.at)
      .slice(0, MAX_DRAFTS);
  } catch {
    return [];
  }
}

function write(userId: string, drafts: readonly FileDraft[]): boolean {
  try {
    if (drafts.length === 0) window.localStorage.removeItem(storageKey(userId));
    else window.localStorage.setItem(storageKey(userId), JSON.stringify(drafts));
    return true;
  } catch {
    // Storage blocked or full.
    return false;
  }
}

/**
 * The drafts of one server, newest first. Reading also removes what expired,
 * so an old text does not stay in the browser until the next write.
 */
export function loadDrafts(userId: string, serverId: string, now: number): FileDraft[] {
  const drafts = read(userId, now);
  try {
    const stored = window.localStorage.getItem(storageKey(userId));
    if (stored !== null && stored !== JSON.stringify(drafts)) write(userId, drafts);
  } catch {
    // Storage blocked: there is nothing to clean up.
  }
  return drafts.filter((draft) => draft.serverId === serverId);
}

export function loadDraft(
  userId: string,
  serverId: string,
  path: string,
  now: number,
): FileDraft | undefined {
  return loadDrafts(userId, serverId, now).find((draft) => draft.path === path);
}

/**
 * Keeps `text` for the file, read fresh, so another tab's drafts stay. A text
 * that cannot be kept (a likely secret, too large) also removes the file's
 * older draft: an outdated copy would only mislead. An empty text has nothing
 * to recover and removes it too. When the storage is full, the oldest drafts of
 * other files make room.
 */
export function storeDraft(
  userId: string,
  serverId: string,
  path: string,
  text: string,
  now: number,
): DraftOutcome {
  const others = read(userId, now).filter(
    (draft) => draft.serverId !== serverId || draft.path !== path,
  );
  const secret = isLikelySecret(path);
  if (secret || text === "" || text.length > MAX_DRAFT_LENGTH) {
    write(userId, others);
    return secret ? "secret" : text === "" ? "stored" : "too_large";
  }
  const draft = { serverId, path, text, at: now };
  for (let count = Math.min(others.length, MAX_DRAFTS - 1); count >= 0; count -= 1) {
    if (write(userId, [draft, ...others.slice(0, count)])) return "stored";
  }
  write(userId, others);
  return "unavailable";
}

/** A file or folder has a new path: its drafts follow, unless the new name suggests a secret. */
export function moveDrafts(
  userId: string,
  serverId: string,
  from: string,
  to: string,
  now: number,
): void {
  const drafts = read(userId, now);
  const isMoved = (draft: FileDraft) => draft.serverId === serverId && isWithin(draft.path, from);
  const moved = drafts
    .filter(isMoved)
    .map((draft) => ({ ...draft, path: to + draft.path.slice(from.length) }));
  if (moved.length === 0) return;
  const replaced = new Set(moved.map((draft) => draft.path));
  const others = drafts.filter(
    (draft) => !isMoved(draft) && !(draft.serverId === serverId && replaced.has(draft.path)),
  );
  write(
    userId,
    [...moved.filter((draft) => !isLikelySecret(draft.path)), ...others].sort(
      (a, b) => b.at - a.at,
    ),
  );
}

/** Removes the drafts of a file, or of every file in a folder. */
export function removeDrafts(userId: string, serverId: string, path: string, now: number): void {
  const drafts = read(userId, now);
  const kept = drafts.filter((draft) => draft.serverId !== serverId || !isWithin(draft.path, path));
  if (kept.length !== drafts.length) write(userId, kept);
}
