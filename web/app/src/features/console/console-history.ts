// TASK-0586 (AC-02): the command history of the console survives a reload.
// It lives in this browser's local storage, per account and per server, and
// is bounded: the newest MAX_COMMANDS commands of the MAX_SERVERS servers used
// last. Signing out removes it (clearConsoleHistory). A command typed while
// the console shows a password prompt is never stored.
import { useCallback, useState } from "react";

/** The newest commands kept per server (↑ ↓ go through them). */
export const MAX_COMMANDS = 100;
/** Servers whose history is kept; the one used longest ago goes first. */
export const MAX_SERVERS = 20;
/** The longest command the console sends (2,048 bytes); longer stored values are dropped. */
const MAX_COMMAND_LENGTH = 2048;

/** Every key of this module starts with it, so signing out finds them all. */
export const HISTORY_KEY_PREFIX = "halvo.console.history.";

interface StoredServer {
  /** When a command was last added (ms since the epoch), for the server bound. */
  at: number;
  commands: string[];
}

type Stored = Record<string, StoredServer>;

function storageKey(userId: string): string {
  return `${HISTORY_KEY_PREFIX}${userId}`;
}

function isCommandList(value: unknown): value is string[] {
  return Array.isArray(value) && value.every((item) => typeof item === "string");
}

/** The stored history of `userId`; anything malformed reads as empty. */
function read(userId: string): Stored {
  let parsed: unknown;
  try {
    parsed = JSON.parse(window.localStorage.getItem(storageKey(userId)) ?? "{}");
  } catch {
    return {};
  }
  if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) return {};
  const result: Stored = {};
  for (const [serverId, entry] of Object.entries(parsed)) {
    if (typeof entry !== "object" || entry === null) continue;
    const { at, commands } = entry as { at?: unknown; commands?: unknown };
    if (typeof at !== "number" || !isCommandList(commands)) continue;
    result[serverId] = {
      at,
      commands: commands
        .filter((command) => command !== "" && command.length <= MAX_COMMAND_LENGTH)
        .slice(-MAX_COMMANDS),
    };
  }
  return result;
}

/** The stored commands of one server, oldest first. */
export function loadHistory(userId: string, serverId: string): string[] {
  return read(userId)[serverId]?.commands ?? [];
}

/**
 * Adds `command` to the server's history (not twice in a row) and stores it,
 * read fresh, so another tab's commands are kept. Returns the new history.
 */
export function storeCommand(
  userId: string,
  serverId: string,
  command: string,
  now = Date.now(),
): string[] {
  const all = read(userId);
  const previous = all[serverId]?.commands ?? [];
  const commands =
    previous.at(-1) === command ? previous : [...previous, command].slice(-MAX_COMMANDS);
  all[serverId] = { at: now, commands };
  const kept = Object.entries(all)
    .sort(([, a], [, b]) => b.at - a.at)
    .slice(0, MAX_SERVERS);
  try {
    window.localStorage.setItem(storageKey(userId), JSON.stringify(Object.fromEntries(kept)));
  } catch {
    // Storage blocked or full: the history still works for this page.
  }
  return commands;
}

/** Removes the console history of every account from this browser (on sign-out). */
export function clearConsoleHistory(): void {
  try {
    const storage = window.localStorage;
    const keys: string[] = [];
    for (let index = 0; index < storage.length; index += 1) {
      const key = storage.key(index);
      if (key?.startsWith(HISTORY_KEY_PREFIX) === true) keys.push(key);
    }
    for (const key of keys) storage.removeItem(key);
  } catch {
    // Storage blocked: nothing was stored either.
  }
}

// The newest output line asks for a password ("Password:", "Enter password
// for admin:", "Passwort:"): the console masks the field and keeps the entry
// out of the history. Output arrives line by line, so only a prompt that ends
// its line is seen.
const PASSWORD_PROMPT = /\b(?:password|passphrase|passwort|kennwort)\b[^:\n]{0,40}:\s*$/iu;

/** Whether the plain output line is a password prompt. */
export function isPasswordPrompt(plain: string): boolean {
  return PASSWORD_PROMPT.test(plain);
}

/**
 * The command history of one server for the command field. Without a
 * signed-in user (`userId` undefined) it stays in memory only. `remember`
 * with `secret` (a password prompt) stores nothing.
 */
export function useCommandHistory(userId: string | undefined, serverId: string | undefined) {
  const scope =
    userId !== undefined && serverId !== undefined ? `${userId}\n${serverId}` : undefined;
  const [state, setState] = useState(() => ({
    scope,
    entries: userId !== undefined && serverId !== undefined ? loadHistory(userId, serverId) : [],
  }));
  // Another server or account (or the session just loaded): its own stored history.
  let entries = state.entries;
  if (state.scope !== scope) {
    entries = userId !== undefined && serverId !== undefined ? loadHistory(userId, serverId) : [];
    setState({ scope, entries });
  }

  const remember = useCallback(
    (command: string, options: { secret?: boolean } = {}) => {
      if (options.secret === true || command === "") return;
      if (userId !== undefined && serverId !== undefined) {
        const stored = storeCommand(userId, serverId, command);
        setState((previous) => ({ scope: previous.scope, entries: stored }));
        return;
      }
      setState((previous) => ({
        scope: previous.scope,
        entries:
          previous.entries.at(-1) === command
            ? previous.entries
            : [...previous.entries, command].slice(-MAX_COMMANDS),
      }));
    },
    [userId, serverId],
  );

  return { entries, remember };
}
