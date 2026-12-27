import { describe, expect, it } from "vitest";
import {
  buildItems,
  fold,
  GROUP_LIMIT,
  highlight,
  matches,
  type PaletteLabels,
  powerActionsFor,
  readRecent,
  rememberRecent,
  sectionsFor,
  sectionsForQuery,
  serverIdOfPath,
  tokensOf,
  wordsOf,
} from "@/components/command-palette/palette-model";
import { makeLastCommand, makeServer, makeUser } from "@/mocks/fixtures";

const labels: PaletteLabels = {
  section: {
    console: "Konsole",
    files: "Dateien",
    backups: "Backups",
    schedules: "Zeitpläne",
    databases: "Datenbanken",
    network: "Netzwerk",
    subusers: "Unterbenutzer",
    mounts: "Mounts",
    startup: "Starteinstellungen",
    activity: "Aktivität",
    webhooks: "Webhooks",
    settings: "Einstellungen",
  },
  power: {
    start: (name) => `${name} starten`,
    restart: (name) => `${name} neu starten`,
    stop: (name) => `${name} stoppen`,
  },
};

const lobby = makeServer({ id: "srv_lobby", name: "Lobby", runtime_state: "running" });
const creative = makeServer({ id: "srv_creative", name: "Creative", runtime_state: "running" });
const survival = makeServer({
  id: "srv_survival",
  name: "Survival-Weltenbummler",
  runtime_state: "offline",
});
const proxy = makeServer({
  id: "srv_proxy",
  name: "Proxy",
  runtime_state: "starting",
  last_command: makeLastCommand({ status: "accepted" }),
});
const servers = [lobby, creative, survival, proxy];
const pages = [
  { to: "/admin" as const, label: "Übersicht" },
  { to: "/admin/nodes" as const, label: "Knoten" },
];
// An owner without admin grants.
const owner = makeUser({ root_admin: false });

function keys(query: string, recent: string[] = [], current?: string) {
  return sectionsForQuery(buildItems(owner, servers, pages, labels), query, recent, current).map(
    (section) => [section.group, section.items.map((item) => item.key)] as const,
  );
}

describe("matching", () => {
  // Task: TASK-0443 AC-01
  it("matches every word prefix, in any order, each token on its own word", () => {
    const words = wordsOf("Lobby Konsole");
    expect(matches(words, tokensOf("Lobby kon"))).toBe(true);
    expect(matches(words, tokensOf("lo ko"))).toBe(true);
    expect(matches(words, tokensOf("kon lob"))).toBe(true);
    expect(matches(words, tokensOf("obby"))).toBe(false);
    // Two tokens cannot share one word.
    expect(matches(wordsOf("Lobby"), tokensOf("lo lob"))).toBe(false);
    // Hyphenated names split into words; accents fold.
    expect(matches(wordsOf("Survival-Weltenbummler"), tokensOf("welt"))).toBe(true);
    expect(matches(wordsOf("Zeitpläne"), tokensOf("zeitplan"))).toBe(true);
    expect(fold("Straße")).toBe("strasse");
  });

  // Task: TASK-0443 AC-01
  it("marks the matched prefixes", () => {
    expect(highlight("Lobby", ["lob"])).toEqual([
      { text: "Lob", hit: true, start: 0 },
      { text: "by", hit: false, start: 3 },
    ]);
    expect(highlight("Zeitpläne", ["zeitpla"])).toEqual([
      { text: "Zeitplä", hit: true, start: 0 },
      { text: "ne", hit: false, start: 7 },
    ]);
    expect(highlight("Survival-Welt", ["welt"])).toEqual([
      { text: "Survival", hit: false, start: 0 },
      { text: "-", hit: false, start: 8 },
      { text: "Welt", hit: true, start: 9 },
    ]);
  });
});

describe("targets", () => {
  // Task: TASK-0443 AC-01
  it("offers only the sections and actions the viewer may use", () => {
    const reader = makeServer({
      runtime_state: "running",
      effective_permissions: ["server.details.read", "server.console.read", "server.power.start"],
    });
    expect(sectionsFor(owner, reader)).toEqual(["console", "mounts"]);
    // Running: start is not offered, and stop/restart are not granted.
    expect(powerActionsFor(owner, reader)).toEqual([]);
    expect(powerActionsFor(owner, lobby)).toEqual(["restart", "stop"]);
    // Offline: start, and restart (it joins an open stop, as on the server page).
    expect(powerActionsFor(owner, survival)).toEqual(["start", "restart"]);
    // Starting: only stop while the start is open, restart too when it stays so
    // (TASK-0667 AC-01, AC-02); a node that is offline: nothing.
    expect(powerActionsFor(owner, proxy)).toEqual(["stop"]);
    const stillStarting = {
      ...proxy,
      last_command: makeLastCommand({ status: "succeeded" }),
    };
    expect(powerActionsFor(owner, stillStarting)).toEqual(["restart", "stop"]);
    expect(powerActionsFor(owner, makeServer({ node_online: false }))).toEqual([]);
  });
});

describe("sectionsForQuery", () => {
  // Task: TASK-0443 AC-01
  it("finds Lobby › Konsole for “Lobby kon”, then the server and its actions", () => {
    expect(keys("Lobby kon")).toEqual([
      ["goto", ["section:srv_lobby:console"]],
      ["servers", ["server:srv_lobby"]],
      ["actions", ["power:srv_lobby:restart", "power:srv_lobby:stop"]],
    ]);
  });

  // Task: TASK-0443 AC-01
  it("puts recent targets first and caps each group", () => {
    const result = keys("l", ["server:srv_lobby"]);
    const goto = result.find(([group]) => group === "goto")?.[1] ?? [];
    expect(goto.length).toBeLessThanOrEqual(GROUP_LIMIT);
    expect(result.find(([group]) => group === "servers")?.[1][0]).toBe("server:srv_lobby");
    // Recent first, then the list order; four rows at most.
    expect(keys("dat", ["section:srv_proxy:files"])).toEqual([
      [
        "goto",
        [
          "section:srv_proxy:files",
          "section:srv_lobby:files",
          "section:srv_lobby:databases",
          "section:srv_creative:files",
        ],
      ],
    ]);
  });

  // Task: TASK-0443 AC-01
  it("opens with the recent targets, then the actions of the open server", () => {
    expect(keys("", ["section:srv_lobby:files", "server:gone"], "srv_creative")).toEqual([
      ["recent", ["section:srv_lobby:files"]],
      ["actions", ["power:srv_creative:restart", "power:srv_creative:stop"]],
      [
        "servers",
        ["server:srv_lobby", "server:srv_creative", "server:srv_survival", "server:srv_proxy"],
      ],
      ["pages", ["page:/admin", "page:/admin/nodes"]],
    ]);
    // Nothing visited and no server open: the first servers and the pages.
    expect(keys("")).toEqual([
      [
        "servers",
        ["server:srv_lobby", "server:srv_creative", "server:srv_survival", "server:srv_proxy"],
      ],
      ["pages", ["page:/admin", "page:/admin/nodes"]],
    ]);
    // A target stands once: visited ones are not repeated in their own group.
    const visited = keys("", ["server:srv_lobby", "page:/admin"]);
    expect(visited).toEqual([
      ["recent", ["server:srv_lobby", "page:/admin"]],
      ["servers", ["server:srv_creative", "server:srv_survival", "server:srv_proxy"]],
      ["pages", ["page:/admin/nodes"]],
    ]);
    expect(keys("minecraft")).toEqual([]);
  });

  it("reads the open server from the path", () => {
    expect(serverIdOfPath("/servers/srv_1/files")).toBe("srv_1");
    expect(serverIdOfPath("/servers")).toBeUndefined();
    expect(serverIdOfPath("/admin/servers/srv_1")).toBeUndefined();
  });
});

describe("recent list", () => {
  // Task: TASK-0443 AC-01
  it("keeps five keys per viewer, newest first, and survives broken storage", () => {
    const storage = window.localStorage;
    storage.clear();
    for (const key of ["a", "b", "c", "d", "e", "f", "b"]) rememberRecent(storage, "u1", key);
    expect(readRecent(storage, "u1")).toEqual(["b", "f", "e", "d", "c"]);
    expect(readRecent(storage, "u2")).toEqual([]);
    storage.setItem("halvo.palette.recent.u3", "{not json");
    expect(readRecent(storage, "u3")).toEqual([]);
    expect(readRecent(undefined, "u1")).toEqual([]);
    storage.clear();
  });
});
