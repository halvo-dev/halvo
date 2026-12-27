// TASK-0443: the Wegweiser palette's model. Pure functions only: which
// targets a viewer has (from data the shell already loads: the server list,
// the server's `effective_permissions`, the main navigation), how a query
// matches them (every word prefix counts, "Lobby kon" → Lobby › Konsole), and
// which recent targets come first. The panel still decides every request (S-01).
import type { Permission } from "@halvo/permissions";
import type { NavPath } from "@/components/layout/nav-model";
import { mayRestartByItself, powerBlocks } from "@/features/servers/server-queries";
import type { Server } from "@/lib/api";
import { type CurrentUser, canPerform } from "@/lib/permissions";

/** The server sections the palette offers, in the order of the server tabs. */
export type ServerSection =
  | "console"
  | "files"
  | "backups"
  | "schedules"
  | "databases"
  | "network"
  | "subusers"
  | "mounts"
  | "startup"
  | "activity"
  | "webhooks"
  | "settings";

export type PowerAction = "start" | "stop" | "restart";

/** The groups of the list, in the mockup's order. */
export type PaletteGroup = "recent" | "goto" | "servers" | "pages" | "actions";

export type PaletteTarget =
  | { kind: "server"; serverId: string }
  | { kind: "section"; serverId: string; section: ServerSection }
  | { kind: "page"; to: NavPath }
  | { kind: "power"; serverId: string; action: PowerAction };

export interface PaletteItem {
  /** Stable across renders and sessions: the recent list stores it. */
  key: string;
  group: Exclude<PaletteGroup, "recent">;
  /** The visible title in parts: "Lobby" › "Konsole", or one part. */
  parts: string[];
  /** The words a query can match (folded). */
  words: string[];
  target: PaletteTarget;
  /** The server the item concerns, for its state mark. */
  server?: Server;
}

/** Lowercase, accents and "ß" folded: "Zeitpläne" → "zeitplane". */
export function fold(text: string): string {
  return text.normalize("NFD").replace(/\p{M}/gu, "").replaceAll("ß", "ss").toLowerCase();
}

/** The words of a title: split at spaces, hyphens, underscores, dots and slashes. */
export function wordsOf(text: string): string[] {
  return fold(text)
    .split(/[\s\-_./]+/)
    .filter((word) => word !== "");
}

/** The query's tokens, folded. */
export function tokensOf(query: string): string[] {
  return wordsOf(query);
}

/**
 * Whether every token starts a different word of the item, in any order:
 * "lo ko", "Lobby kon" and "kon lob" all find Lobby › Konsole.
 */
export function matches(words: readonly string[], tokens: readonly string[]): boolean {
  if (tokens.length === 0) return false;
  const used = new Set<number>();
  // Longer tokens first, so "s" cannot take the word "survival" needs.
  const ordered = [...tokens].sort((a, b) => b.length - a.length);
  for (const token of ordered) {
    const index = words.findIndex((word, i) => !used.has(i) && word.startsWith(token));
    if (index === -1) return false;
    used.add(index);
  }
  return true;
}

/**
 * The text of one title part split into runs, the matched word prefixes
 * marked. `start` is the run's offset in `text` (a stable React key).
 */
export function highlight(
  text: string,
  tokens: readonly string[],
): { text: string; hit: boolean; start: number }[] {
  const runs: { text: string; hit: boolean; start: number }[] = [];
  let offset = 0;
  for (const piece of text.split(/([\s\-_./]+)/)) {
    if (piece === "") continue;
    const folded = fold(piece);
    const token = [...tokens]
      .sort((a, b) => b.length - a.length)
      .find((candidate) => folded.startsWith(candidate));
    // Folding keeps the length of letters it strips marks from (NFD then drop),
    // except "ß" → "ss"; count the original characters that make up the prefix.
    let length = 0;
    if (token !== undefined) {
      let consumed = 0;
      while (length < piece.length && consumed < token.length) {
        consumed += fold(piece.charAt(length)).length;
        length += 1;
      }
    }
    if (length > 0) runs.push({ text: piece.slice(0, length), hit: true, start: offset });
    if (length < piece.length) {
      runs.push({ text: piece.slice(length), hit: false, start: offset + length });
    }
    offset += piece.length;
  }
  return runs;
}

/** The labels the model needs, in the UI language. */
export interface PaletteLabels {
  section: Record<ServerSection, string>;
  /** The action's title with the server's name: "Lobby neu starten". */
  power: Record<PowerAction, (name: string) => string>;
}

/** A page of the main navigation the viewer may open. */
export interface PalettePage {
  to: NavPath;
  label: string;
}

/**
 * The server sections the viewer may open: the same checks as the server tab
 * row (`features/servers/server-tabs.tsx`); "console" is the overview, where
 * the console lives, offered with `server.console.read`.
 */
export function sectionsFor(user: CurrentUser | undefined, server: Server): ServerSection[] {
  const can = (key: Permission) => canPerform(user, key, server);
  const adminRead = can("admin.servers.read");
  const shown: Record<ServerSection, boolean> = {
    console: can("server.console.read"),
    files: can("server.files.read"),
    backups: can("server.backups.read") || adminRead,
    schedules: can("server.schedules.read"),
    databases: can("server.databases.read") || adminRead,
    network: can("server.allocations.read") || can("admin.servers.allocations"),
    subusers: can("server.subusers.read") || (server.subuser_id ?? null) !== null,
    mounts: can("server.details.read") || adminRead,
    startup: can("server.startup.read") || adminRead,
    activity: can("server.activity.read"),
    webhooks: can("server.webhooks.read"),
    settings:
      can("server.settings.rename") ||
      can("server.settings.change_icon") ||
      can("server.settings.reinstall") ||
      adminRead,
  };
  return (Object.keys(shown) as ServerSection[]).filter((section) => shown[section]);
}

/**
 * The power actions the viewer can take now, by the same rules as the server
 * page's `PowerControls` (`features/servers/power-controls.tsx`): Start shows
 * unless the server is running, starting or stopping; Stop unless it is
 * offline, and also then while it may restart by itself after a crash
 * (TASK-0643); Restart always (it joins an open stop, SPEC-0005 D31/D50). Each
 * needs its `server.power.*` key, and the shared `powerBlocks` (the panel's
 * rules) decides whether it is available; the palette lists only available
 * ones. `power-actions.test.tsx` renders `PowerControls` for every state and
 * compares, so the two cannot drift.
 */
export function powerActionsFor(user: CurrentUser | undefined, server: Server): PowerAction[] {
  const blocks = powerBlocks(server);
  const state = server.runtime_state;
  const shown: Record<PowerAction, boolean> = {
    start:
      canPerform(user, "server.power.start", server) &&
      state !== "running" &&
      state !== "starting" &&
      state !== "stopping",
    restart: canPerform(user, "server.power.restart", server),
    stop:
      canPerform(user, "server.power.stop", server) &&
      (state !== "offline" || mayRestartByItself(server)),
  };
  return (["start", "restart", "stop"] as const).filter(
    (action) => shown[action] && blocks[action] === undefined,
  );
}

/** Every target of the viewer: server sections, servers, pages, actions. */
export function buildItems(
  user: CurrentUser | undefined,
  servers: readonly Server[],
  pages: readonly PalettePage[],
  labels: PaletteLabels,
): PaletteItem[] {
  const items: PaletteItem[] = [];
  for (const server of servers) {
    for (const section of sectionsFor(user, server)) {
      const label = labels.section[section];
      items.push({
        key: `section:${server.id}:${section}`,
        group: "goto",
        parts: [server.name, label],
        words: [...wordsOf(server.name), ...wordsOf(label)],
        target: { kind: "section", serverId: server.id, section },
        server,
      });
    }
  }
  for (const server of servers) {
    items.push({
      key: `server:${server.id}`,
      group: "servers",
      parts: [server.name],
      words: wordsOf(server.name),
      target: { kind: "server", serverId: server.id },
      server,
    });
  }
  for (const page of pages) {
    items.push({
      key: `page:${page.to}`,
      group: "pages",
      parts: [page.label],
      words: wordsOf(page.label),
      target: { kind: "page", to: page.to },
    });
  }
  for (const server of servers) {
    for (const action of powerActionsFor(user, server)) {
      const title = labels.power[action](server.name);
      items.push({
        key: `power:${server.id}:${action}`,
        group: "actions",
        parts: [title],
        words: wordsOf(title),
        target: { kind: "power", serverId: server.id, action },
        server,
      });
    }
  }
  return items;
}

/** A type, not an interface: Base UI's grouped items take an index signature. */
export type PaletteSection = {
  group: PaletteGroup;
  items: PaletteItem[];
};

/** At most this many rows per group (the mockup's lists); typing narrows. */
export const GROUP_LIMIT = 4;
/** At most this many recent targets are kept and shown. */
export const RECENT_LIMIT = 5;

const GROUP_ORDER: Exclude<PaletteGroup, "recent">[] = ["goto", "servers", "pages", "actions"];

/**
 * The sections of the list for `query`.
 *
 * Empty query: the recent targets, then the actions of the server whose page
 * is open; without either, the first servers. Otherwise: the matches per
 * group, recent targets first inside each group. With more than one token, the server and its actions matched by the
 * words before the last one are added (typing "Lobby kon" still offers "Lobby"
 * and "Lobby neu starten" below the section it found). Groups with a full
 * match come first.
 */
export function sectionsForQuery(
  items: readonly PaletteItem[],
  query: string,
  recent: readonly string[],
  currentServerId: string | undefined,
): PaletteSection[] {
  const tokens = tokensOf(query);
  const byKey = new Map(items.map((item) => [item.key, item]));
  if (tokens.length === 0) {
    const recentItems = recent
      .map((key) => byKey.get(key))
      .filter((item): item is PaletteItem => item !== undefined)
      .slice(0, RECENT_LIMIT);
    const shown = new Set(recentItems.map((item) => item.key));
    const actions = items.filter(
      (item) =>
        item.group === "actions" &&
        currentServerId !== undefined &&
        item.target.kind === "power" &&
        item.target.serverId === currentServerId &&
        !shown.has(item.key),
    );
    // What was visited comes first; the first servers and the pages of the main
    // navigation follow, so an empty field shows what the palette can open.
    const first = (group: "servers" | "pages") =>
      items.filter((item) => item.group === group && !shown.has(item.key)).slice(0, GROUP_LIMIT);
    return [
      { group: "recent" as const, items: recentItems },
      { group: "actions" as const, items: actions },
      { group: "servers" as const, items: first("servers") },
      { group: "pages" as const, items: first("pages") },
    ].filter((section) => section.items.length > 0);
  }
  const rank = (item: PaletteItem) => {
    const index = recent.indexOf(item.key);
    return index === -1 ? recent.length : index;
  };
  const full = items.filter((item) => matches(item.words, tokens));
  const fullKeys = new Set(full.map((item) => item.key));
  const context =
    tokens.length > 1
      ? items.filter(
          (item) =>
            (item.group === "servers" || item.group === "actions") &&
            !fullKeys.has(item.key) &&
            matches(item.words, tokens.slice(0, -1)),
        )
      : [];
  const sections = GROUP_ORDER.map((group) => {
    const own = full.filter((item) => item.group === group);
    // Stable sort: recent first, then the list order (servers as listed).
    const sorted = [...own].sort((a, b) => rank(a) - rank(b));
    const extra = context.filter((item) => item.group === group);
    return {
      group,
      full: own.length > 0,
      items: [...sorted, ...extra].slice(0, GROUP_LIMIT),
    };
  }).filter((section) => section.items.length > 0);
  // Groups with a full match before groups that only hold context.
  const ordered = [
    ...sections.filter((section) => section.full),
    ...sections.filter((section) => !section.full),
  ];
  return ordered.map(({ group, items: shown }) => ({ group, items: shown }));
}

/** The server whose page is open, from the path ("/servers/<id>/…"). */
export function serverIdOfPath(pathname: string): string | undefined {
  const match = /^\/servers\/([^/]+)/.exec(pathname);
  return match?.[1] === undefined ? undefined : decodeURIComponent(match[1]);
}

/** Where the recent targets are kept: per viewer, in this browser only (a convenience). */
export function recentStorageKey(userId: string): string {
  return `halvo.palette.recent.${userId}`;
}

export function readRecent(storage: Storage | undefined, userId: string): string[] {
  try {
    const raw = storage?.getItem(recentStorageKey(userId));
    if (raw === null || raw === undefined) return [];
    const parsed: unknown = JSON.parse(raw);
    return Array.isArray(parsed)
      ? parsed.filter((key): key is string => typeof key === "string").slice(0, RECENT_LIMIT)
      : [];
  } catch {
    return [];
  }
}

/** Puts `key` first; actions are not remembered (they are one-off). */
export function rememberRecent(
  storage: Storage | undefined,
  userId: string,
  key: string,
): string[] {
  const next = [key, ...readRecent(storage, userId).filter((other) => other !== key)].slice(
    0,
    RECENT_LIMIT,
  );
  try {
    storage?.setItem(recentStorageKey(userId), JSON.stringify(next));
  } catch {
    // Private mode or a full quota: the palette works without it.
  }
  return next;
}
