// TASK-0588 (AC-02): the text of a new file that was never saved survives a
// reload or a crashed tab. It lives in this browser's local storage, one key
// per account and one entry per server and file, and is bounded in size, number
// and age. Saving, discarding, deleting the file and signing out
// (clearFileDrafts in upload-session.ts) remove it. Files whose name suggests
// a secret are never stored.
import { baseName, isWithin } from "@/features/files/paths";
import { DRAFT_KEY_PREFIX } from "@/features/files/upload-session";

/** The longest text that is kept, in UTF-16 units (at most 512 KiB of storage). */
export const MAX_DRAFT_LENGTH = 256 * 1024;
/** Drafts kept per account; the one changed longest ago goes first. */
export const MAX_DRAFTS = 5;
export const DRAFT_MAX_AGE_DAYS = 7;
const MAX_AGE_MS = DRAFT_MAX_AGE_DAYS * 24 * 60 * 60 * 1000;

export interface FileDraft {
  serverId: string;
  path: string;
  text: string;
  /** When the text was last kept (ms since the epoch). */
  at: number;
}

/** What became of a text that should be kept. */
export type DraftOutcome = "stored" | "secret" | "too_large" | "unavailable";

const SECRET_FILES =
  /^(?:\.env(?:\..*)?|.*\.env|\.htpasswd|\.netrc|\.npmrc|\.pgpass|id_(?:rsa|dsa|ecdsa|ed25519).*|.*\.(?:jks|kdbx|key|keystore|p12|pem|pfx|ppk|secret))$/;
const SECRET_WORDS = /secret|passw|credential|token|api[-_.]?key|private[-_.]?key/;

/** Whether the path suggests that the file holds a secret (Velocity's forwarding.secret, .env, keys). */
export function isLikelySecret(path: string): boolean {
  const lower = path.toLowerCase();
  return SECRET_FILES.test(baseName(lower)) || SECRET_WORDS.test(lower);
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
      .filter((draft) => Math.abs(now - draft.at) <= MAX_AGE_MS)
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
 * to recover and removes it too.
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
  const drafts = [{ serverId, path, text, at: now }, ...others].slice(0, MAX_DRAFTS);
  return write(userId, drafts) ? "stored" : "unavailable";
}

/** Removes the drafts of a file, or of every file in a folder. */
export function removeDrafts(userId: string, serverId: string, path: string, now: number): void {
  const drafts = read(userId, now);
  const kept = drafts.filter((draft) => draft.serverId !== serverId || !isWithin(draft.path, path));
  if (kept.length !== drafts.length) write(userId, kept);
}
