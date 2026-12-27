// TASK-0588 (AC-02): what the signed-in shell must know about the kept drafts
// of new files without loading the file manager: where they are, when they
// expire and how to remove them. The drafts themselves are read and written in
// file-drafts.ts. This module imports nothing, so it stays small in the shell.

/** Every key of the drafts starts with it, followed by the account's ID. */
export const DRAFT_KEY_PREFIX = "halvo.files.drafts.";
/** Changes with every sign-out, in every tab: an editor opened before it stops keeping text. */
const SESSION_KEY = "halvo.files.drafts-session";
export const DRAFT_MAX_AGE_DAYS = 7;
const MAX_AGE_MS = DRAFT_MAX_AGE_DAYS * 24 * 60 * 60 * 1000;

export function isDraftExpired(at: number, now: number): boolean {
  return Math.abs(now - at) > MAX_AGE_MS;
}

function draftKeys(storage: Storage): string[] {
  const keys: string[] = [];
  for (let index = 0; index < storage.length; index += 1) {
    const key = storage.key(index);
    if (key?.startsWith(DRAFT_KEY_PREFIX) === true) keys.push(key);
  }
  return keys;
}

/** The signed-in session the drafts belong to; compare it with an earlier value. */
export function draftSession(): string | null {
  try {
    return window.localStorage.getItem(SESSION_KEY);
  } catch {
    return null;
  }
}

/** Signed out: removes the kept drafts of every account and stops open editors in every tab. */
export function clearFileDrafts(): void {
  try {
    const storage = window.localStorage;
    for (const key of draftKeys(storage)) storage.removeItem(key);
    storage.setItem(SESSION_KEY, `${Date.now()}.${Math.random()}`);
  } catch {
    // Storage blocked: nothing was stored either.
  }
}

/** The part of the stored value that has not expired; undefined when nothing is left. */
function unexpired(value: string | null, now: number): string | undefined {
  let drafts: unknown;
  try {
    drafts = JSON.parse(value ?? "");
  } catch {
    return undefined;
  }
  if (!Array.isArray(drafts)) return undefined;
  const kept = drafts.filter((draft: unknown) => {
    const at = (draft as { at?: unknown } | null)?.at;
    return typeof at === "number" && !isDraftExpired(at, now);
  });
  return kept.length === 0 ? undefined : JSON.stringify(kept);
}

/**
 * The signed-in area opened for `userId`: what another account left (a closed
 * tab, an expired session) and what expired goes, without opening a files page.
 */
export function tidyFileDrafts(userId: string, now: number): void {
  try {
    const storage = window.localStorage;
    for (const key of draftKeys(storage)) {
      const stored = storage.getItem(key);
      const kept = key === DRAFT_KEY_PREFIX + userId ? unexpired(stored, now) : undefined;
      if (kept === undefined) storage.removeItem(key);
      else if (kept !== stored) storage.setItem(key, kept);
    }
  } catch {
    // Storage blocked: there is nothing to clean up.
  }
}
