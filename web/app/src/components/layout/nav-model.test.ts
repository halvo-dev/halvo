// TASK-0253 AC-02/AC-04: grouping, permission filtering and the stored
// open/closed state of the main navigation.
import { describe, expect, it } from "vitest";
import {
  activeGroupOf,
  GROUP_STATE_KEY,
  groupNavEntries,
  isGroupOpen,
  type NavCandidate,
  pathMatches,
  readGroupState,
  writeGroupState,
} from "@/components/layout/nav-model";

type Entry = { to: string; exact?: boolean };

const candidates = (allowed: (to: string) => boolean): NavCandidate<Entry>[] => [
  { allowed: true, entry: { to: "/admin", exact: true } },
  { allowed: true, entry: { to: "/servers" } },
  { group: "system", allowed: allowed("/admin/health"), entry: { to: "/admin/health" } },
  { group: "servers", allowed: allowed("/admin/servers"), entry: { to: "/admin/servers" } },
  { group: "access", allowed: allowed("/admin/users"), entry: { to: "/admin/users" } },
  { group: "servers", allowed: allowed("/admin/eggs"), entry: { to: "/admin/eggs" } },
  { group: "infrastructure", allowed: allowed("/admin/nodes"), entry: { to: "/admin/nodes" } },
];

function memoryStorage(initial: Record<string, string> = {}) {
  const values = new Map(Object.entries(initial));
  return {
    getItem: (key: string) => values.get(key) ?? null,
    setItem: (key: string, value: string) => void values.set(key, value),
    values,
  };
}

describe("groupNavEntries", () => {
  it("puts the ungrouped entries first and the groups in their fixed order", () => {
    const sections = groupNavEntries(candidates(() => true));
    expect(sections.map((section) => section.id)).toEqual([
      undefined,
      "servers",
      "infrastructure",
      "access",
      "system",
    ]);
    expect(sections[0]?.entries.map((entry) => entry.to)).toEqual(["/admin", "/servers"]);
    // Inside a group the candidates keep their order.
    expect(sections[1]?.entries.map((entry) => entry.to)).toEqual([
      "/admin/servers",
      "/admin/eggs",
    ]);
  });

  it("drops forbidden entries and every group left without one", () => {
    const sections = groupNavEntries(candidates((to) => to === "/admin/eggs"));
    expect(sections.map((section) => section.id)).toEqual([undefined, "servers"]);
    expect(sections[1]?.entries.map((entry) => entry.to)).toEqual(["/admin/eggs"]);
  });

  it("shows a user without admin grants only Dashboard and Servers, without headings", () => {
    const sections = groupNavEntries(candidates(() => false));
    expect(sections).toEqual([
      { id: undefined, entries: [{ to: "/admin", exact: true }, { to: "/servers" }] },
    ]);
  });
});

describe("active group", () => {
  const sections = groupNavEntries(candidates(() => true));

  it("matches a path, a page below it and ignores a trailing slash", () => {
    expect(pathMatches("/admin/nodes", "/admin/nodes")).toBe(true);
    expect(pathMatches("/admin/nodes/node_1/", "/admin/nodes")).toBe(true);
    expect(pathMatches("/admin/nodes-old", "/admin/nodes")).toBe(false);
    expect(pathMatches("/admin/nodes", "/admin", true)).toBe(false);
  });

  it("is the group of the current page, none for the top entries", () => {
    expect(activeGroupOf(sections, "/admin/nodes/node_1")).toBe("infrastructure");
    expect(activeGroupOf(sections, "/admin/health")).toBe("system");
    expect(activeGroupOf(sections, "/admin")).toBeUndefined();
    expect(activeGroupOf(sections, "/servers/srv_1")).toBeUndefined();
  });
});

describe("stored group state", () => {
  it("closes every group until the browser stores a choice, then the choice wins", () => {
    const state = readGroupState(memoryStorage());
    for (const id of ["servers", "infrastructure", "access", "system"] as const) {
      expect(isGroupOpen(state, id)).toBe(false);
    }
    const stored = readGroupState(memoryStorage({ [GROUP_STATE_KEY]: '{"access":true}' }));
    expect(isGroupOpen(stored, "access")).toBe(true);
    expect(isGroupOpen(stored, "system")).toBe(false);
  });

  it("round-trips a choice and keeps only known groups with boolean values", () => {
    const storage = memoryStorage();
    writeGroupState(storage, { access: false, system: true });
    expect(readGroupState(storage)).toEqual({ access: false, system: true });
    storage.setItem(
      GROUP_STATE_KEY,
      JSON.stringify({ access: false, system: "yes", __proto__: true, other: false }),
    );
    expect(readGroupState(storage)).toEqual({ access: false });
    expect(isGroupOpen(readGroupState(storage), "access")).toBe(false);
  });

  it("falls back to the defaults for a broken value or blocked storage", () => {
    expect(readGroupState(memoryStorage({ [GROUP_STATE_KEY]: "{not json" }))).toEqual({});
    expect(readGroupState(memoryStorage({ [GROUP_STATE_KEY]: "[false]" }))).toEqual({});
    const blocked = {
      getItem: () => {
        throw new DOMException("blocked", "SecurityError");
      },
      setItem: () => {
        throw new DOMException("full", "QuotaExceededError");
      },
    };
    expect(readGroupState(blocked)).toEqual({});
    expect(() => writeGroupState(blocked, { access: false })).not.toThrow();
    expect(readGroupState(undefined)).toEqual({});
  });
});
