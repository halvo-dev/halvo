// TASK-0253 AC-02/AC-04: grouping, permission filtering and the stored
// open/closed state of the main navigation.
import { describe, expect, it } from "vitest";
import {
  activeGroupOf,
  entryLabelOf,
  GROUP_STATE_KEY,
  groupNavEntries,
  isGroupOpen,
  NAV_GROUP_IDS,
  NAV_PATHS,
  type NavCandidate,
  pathMatches,
  readGroupState,
  readSidebarHidden,
  SIDEBAR_HIDDEN_KEY,
  splitNavigation,
  writeGroupState,
  writeSidebarHidden,
} from "@/components/layout/nav-model";

type Entry = { to: string; exact?: boolean };

const candidates = (allowed: (to: string) => boolean): NavCandidate<Entry>[] => [
  { allowed: true, entry: { to: "/admin", exact: true } },
  { allowed: true, entry: { to: "/servers" } },
  { group: "system", allowed: allowed("/admin/health"), entry: { to: "/admin/health" } },
  { group: "management", allowed: allowed("/admin/servers"), entry: { to: "/admin/servers" } },
  { group: "foot", allowed: allowed("/admin/settings"), entry: { to: "/admin/settings" } },
  { group: "access", allowed: allowed("/admin/webhooks"), entry: { to: "/admin/webhooks" } },
  { group: "management", allowed: allowed("/admin/eggs"), entry: { to: "/admin/eggs" } },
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
  it("puts the ungrouped entries first and the groups in their fixed order, the foot last", () => {
    const sections = groupNavEntries(candidates(() => true));
    expect(sections.map((section) => section.id)).toEqual([
      undefined,
      "infrastructure",
      "management",
      "access",
      "system",
      "foot",
    ]);
    expect(sections[0]?.entries.map((entry) => entry.to)).toEqual(["/admin", "/servers"]);
    // Inside a group the candidates keep their order.
    expect(sections[2]?.entries.map((entry) => entry.to)).toEqual([
      "/admin/servers",
      "/admin/eggs",
    ]);
  });

  it("drops forbidden entries and every group left without one", () => {
    const sections = groupNavEntries(candidates((to) => to === "/admin/eggs"));
    expect(sections.map((section) => section.id)).toEqual([undefined, "management"]);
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
    // The foot is no group: it never folds.
    expect(activeGroupOf(sections, "/admin/settings/mail")).toBeUndefined();
    expect(activeGroupOf(sections, "/servers/srv_1")).toBeUndefined();
  });
});

describe("every admin page", () => {
  const pages = Object.keys(import.meta.glob("/src/routes/_app/admin/**/*.tsx")).map((file) =>
    file
      .replace("/src/routes/_app", "")
      .replace(/(\/index)?\.tsx$/, "")
      .replace(/\$\w+/g, "id_1"),
  );
  const entries = NAV_PATHS.map((to) => ({ to, label: to, exact: to === "/admin" }));

  it("belongs to an entry, so the sidebar marks it and the header names it", () => {
    expect(pages.length).toBeGreaterThan(40);
    expect(pages.filter((page) => entryLabelOf(entries, page) === undefined)).toEqual([]);
  });

  it("counts the egg index as Eggs", () => {
    expect(entryLabelOf(entries, "/admin/egg-index")).toBe("/admin/eggs");
    const sections = groupNavEntries(candidates(() => true));
    expect(activeGroupOf(sections, "/admin/egg-index")).toBe("management");
  });
});

describe("stored group state", () => {
  it("opens Infrastructure and Management until the browser stores a choice, then the choice wins", () => {
    const state = readGroupState(memoryStorage());
    expect(NAV_GROUP_IDS.map((id) => [id, isGroupOpen(state, id)])).toEqual([
      ["infrastructure", true],
      ["management", true],
      ["access", false],
      ["system", false],
    ]);
    const stored = readGroupState(
      memoryStorage({ [GROUP_STATE_KEY]: '{"access":true,"management":false}' }),
    );
    expect(isGroupOpen(stored, "management")).toBe(false);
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

describe("page context", () => {
  const entries = [
    { to: "/admin", label: "Dashboard", exact: true },
    { to: "/servers", label: "Servers" },
    { to: "/admin/servers", label: "All servers" },
  ];

  it("is the label of the entry the page belongs to, none for an unknown page", () => {
    expect(entryLabelOf(entries, "/admin")).toBe("Dashboard");
    expect(entryLabelOf(entries, "/servers/srv_1/files")).toBe("Servers");
    expect(entryLabelOf(entries, "/admin/servers/new")).toBe("All servers");
    expect(entryLabelOf(entries, "/admin/unknown")).toBeUndefined();
  });
});

describe("hidden sidebar", () => {
  it("is shown until this browser hides it, and survives blocked storage", () => {
    const storage = memoryStorage();
    expect(readSidebarHidden(storage)).toBe(false);
    writeSidebarHidden(storage, true);
    expect(storage.values.get(SIDEBAR_HIDDEN_KEY)).toBe("true");
    expect(readSidebarHidden(storage)).toBe(true);
    writeSidebarHidden(storage, false);
    expect(readSidebarHidden(storage)).toBe(false);
    expect(readSidebarHidden(undefined)).toBe(false);
    const blocked = {
      getItem: () => {
        throw new DOMException("blocked", "SecurityError");
      },
      setItem: () => {
        throw new DOMException("full", "QuotaExceededError");
      },
    };
    expect(readSidebarHidden(blocked)).toBe(false);
    expect(() => writeSidebarHidden(blocked, true)).not.toThrow();
  });
});

// Task: TASK-0600 AC-01
describe("splitNavigation", () => {
  const paths = (entries: Entry[]) => entries.map((entry) => entry.to);
  const all = groupNavEntries(candidates(() => true));

  it("gives every entry one place in every layout", () => {
    const everything = paths(all.flatMap((section) => section.entries));
    for (const wanted of ["sidebar", "top", "mixed"] as const) {
      const { layout, bar, side } = splitNavigation(all, wanted);
      expect(layout).toBe(wanted);
      expect([...paths(bar), ...paths(side.flatMap((section) => section.entries))]).toEqual(
        everything,
      );
    }
  });

  it("puts the everyday pages into the bar and the groups and the foot into the sidebar", () => {
    const { bar, side } = splitNavigation(all, "mixed");
    expect(paths(bar)).toEqual(["/admin", "/servers"]);
    expect(side.map((section) => section.id)).toEqual([
      "infrastructure",
      "management",
      "access",
      "system",
      "foot",
    ]);
  });

  it("shows one bar when no admin group would stand in the sidebar", () => {
    for (const allowed of [() => false, (to: string) => to === "/admin/settings"]) {
      const sections = groupNavEntries(candidates(allowed));
      const { layout, bar, side } = splitNavigation(sections, "mixed");
      expect(layout).toBe("top");
      expect(paths(bar)).toEqual(paths(sections.flatMap((section) => section.entries)));
      expect(side).toEqual([]);
    }
  });
});
