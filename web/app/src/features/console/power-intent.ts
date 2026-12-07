// TASK-0433 (review B1, B2): the console's crash summary must not call a stop
// "unexpected" that this browser asked for. The power controls note the
// intent before they send stop, restart or kill; the console consumes it at
// the first state change away from running. The intent belongs to that one
// shutdown: once consumed (or after a minute without a change, e.g. a
// refused command) a later running → offline is classified on its own.

/** How long an unconsumed intent explains a stop (a refused command never stops the server). */
export const INTENT_TTL_MS = 60_000;

const intents = new Map<string, number>();

/** The power controls are about to send stop, restart or kill for `serverId`. */
export function noteDeliberateStop(serverId: string, now: number = Date.now()): void {
  intents.set(serverId, now);
}

/** The command was refused or failed to send: it explains nothing. */
export function dropDeliberateStop(serverId: string): void {
  intents.delete(serverId);
}

/** Whether a fresh intent exists; it is consumed either way. */
export function consumeDeliberateStop(serverId: string, now: number = Date.now()): boolean {
  const at = intents.get(serverId);
  intents.delete(serverId);
  return at !== undefined && now - at <= INTENT_TTL_MS;
}

// TASK-0442 "Erstes Licht": the same kind of note for a start (or restart) this
// browser sent, so the views that show the server coming up (the console head,
// the server list) mark that moment only for their own viewer's command. Every
// start entry point calls `noteStart`; the view that lit drops the note, so a
// later change (another viewer's restart) does not light again.

/**
 * The start note's life, as specified (TASK-0442 review B2): a start that has
 * not brought the server up within a minute explains nothing any more. Kept
 * separate from INTENT_TTL_MS (the stop note) although both are a minute.
 */
export const START_TTL_MS = 60_000;

const starts = new Map<string, number>();

/** This browser is about to send start or restart for `serverId`; returns the note's ID. */
export function noteStart(serverId: string, now: number = Date.now()): number {
  starts.set(serverId, now);
  return now;
}

/** The command was refused, failed, expired or was given up, or a view has marked the moment. */
export function dropStart(serverId: string): void {
  starts.delete(serverId);
}

/** The ID of a fresh start note for `serverId`, without using it up. */
export function peekStart(serverId: string, now: number = Date.now()): number | undefined {
  const at = starts.get(serverId);
  return at !== undefined && now - at <= START_TTL_MS ? at : undefined;
}
