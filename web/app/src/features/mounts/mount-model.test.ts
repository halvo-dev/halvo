// SPEC-0011 D15–D17, D32, D47(5) (TASK-0109, TASK-0103 forward note): the
// mount path rules as the editor checks them — UTF-8 bytes per segment and in
// total, the segment rules and the reserved targets — and the update diff.
import { setupI18n } from "@lingui/core";
import { describe, expect, it } from "vitest";
import {
  checkMountDraft,
  type Mount,
  mountCreate,
  mountDraft,
  mountUpdate,
  narrowsAssignments,
  nodesSkippingTarget,
  pathBytes,
  pathProblem,
} from "@/features/mounts/mount-model";
import { problemMessage } from "@/lib/problem-messages";
import { messages as de } from "@/locales/de/messages.po";
import { messages as en } from "@/locales/en/messages.po";
import { makeResourceNode } from "@/mocks/fixtures";

const segment = (bytes: number) => "a".repeat(bytes);

// Task: TASK-0708 AC-02
describe("nodesSkippingTarget", () => {
  const at = "2026-12-28T08:00:00Z";
  const old = makeResourceNode({ name: "old", last_seen_at: at, data_mount_targets_allowed: null });
  const strict = makeResourceNode({
    name: "strict",
    last_seen_at: at,
    data_mount_targets_allowed: false,
  });
  const open = makeResourceNode({
    name: "open",
    last_seen_at: at,
    data_mount_targets_allowed: true,
  });
  const fresh = makeResourceNode({
    name: "fresh",
    last_seen_at: null,
    data_mount_targets_allowed: null,
  });
  const nodes = [old, strict, open, fresh];

  it("names the old nodes for a target outside /mnt, and not one that never connected", () => {
    expect(nodesSkippingTarget("/opt/maps", nodes)).toEqual({ outdated: [old], refusing: [] });
  });

  it("names the nodes that do not allow a target among the server's files", () => {
    expect(nodesSkippingTarget("/home/container/maps", nodes)).toEqual({
      outdated: [old],
      refusing: [strict],
    });
  });

  it("names none for a target below /mnt", () => {
    expect(nodesSkippingTarget("/mnt/maps", nodes)).toEqual({ outdated: [], refusing: [] });
  });
});

describe("pathProblem (D47(5))", () => {
  it.each([
    "/srv/.cache",
    "/srv/halvo mounts/maps with spaces",
    "/srv/Größe/Übersicht/地图",
    `/srv/${segment(255)}`,
    // Longer than 255 bytes in total, made of valid segments.
    `/srv/${segment(200)}/${segment(200)}`,
    "/srv/..hidden",
    "/srv/...",
  ])("accepts the host path %s", (path) => {
    expect(pathProblem(path, "source")).toBeUndefined();
  });

  it.each([
    ["", "required"],
    ["srv/maps", "not_absolute"],
    ["/srv//maps", "empty_segment"],
    ["/srv/maps/", "trailing_slash"],
    ["/srv/./maps", "dot_segment"],
    ["/srv/../etc", "dot_segment"],
    ["/srv/a\u0000b", "control"],
    ["/srv/a\nb", "control"],
    ["/srv/a\u007fb", "control"],
    ["/srv/a\u0085b", "control"],
    ["/srv/a\u009fb", "control"],
    [`/srv/${segment(256)}`, "segment_too_long"],
    // 128 × é is 256 bytes in UTF-8 but only 128 characters.
    [`/srv/${"é".repeat(128)}`, "segment_too_long"],
  ] as const)("refuses the host path %j with %s", (path, problem) => {
    expect(pathProblem(path, "source")).toBe(problem);
  });

  it("counts the whole path in bytes against 4096", () => {
    // "/" + 16 segments of 255 bytes + 15 separators = 4096 bytes: allowed.
    const base = `/${Array.from({ length: 16 }, () => segment(255)).join("/")}`;
    expect(utf8(base)).toBe(4096);
    expect(pathProblem(base, "source")).toBeUndefined();
    // 17 segments of 240 bytes + 17 slashes = 4097 bytes, every segment valid.
    const longer = `/${Array.from({ length: 17 }, () => segment(240)).join("/")}`;
    expect(utf8(longer)).toBe(4097);
    expect(pathProblem(longer, "source")).toBe("too_long");
  });

  // Task: TASK-0708 AC-01
  it("takes container paths outside /mnt/, but none of the system (SPEC-0017 D6)", () => {
    expect(pathProblem("/mnt/maps", "target")).toBeUndefined();
    expect(pathProblem("/mnt/Größe/Karten", "target")).toBeUndefined();
    expect(pathProblem("/mnt", "target")).toBeUndefined();
    expect(pathProblem("/home/container/maps", "target")).toBeUndefined();
    expect(pathProblem("/opt/maps", "target")).toBeUndefined();
    expect(pathProblem("/home/container", "target")).toBe("reserved");
    expect(pathProblem("/etc/hosts/x", "target")).toBe("reserved");
    expect(pathProblem("/mnt/", "target")).toBe("trailing_slash");
  });

  it("reports the byte counts the editor shows", () => {
    expect(pathBytes("/srv/Größe")).toEqual({ total: 12, longestSegment: 7 });
  });
});

function utf8(value: string): number {
  return new TextEncoder().encode(value).length;
}

const saved: Mount = {
  id: "mnt_01jd0000000000000000000001",
  name: "Maps",
  description: "",
  source_path: "/srv/maps",
  target_path: "/mnt/maps",
  read_only: true,
  user_mountable: true,
  node_ids: [],
  egg_ids: ["egg_01jd0000000000000000000002"],
  created_at: "2026-11-25T08:00:00Z",
};

describe("mount drafts", () => {
  it("starts read-only, not user-mountable and below /mnt/ (MountCreate defaults)", () => {
    const draft = mountDraft();
    expect(draft).toMatchObject({ readOnly: true, userMountable: false, targetPath: "/mnt/" });
    expect(checkMountDraft(draft).map((problem) => problem.field)).toEqual([
      "name",
      "source_path",
      "target_path",
    ]);
  });

  it("checks the name and description bounds", () => {
    const draft = { ...mountDraft(saved), name: "x".repeat(65), description: "y".repeat(513) };
    expect(checkMountDraft(draft)).toEqual([
      { field: "name", kind: "too_long" },
      { field: "description", kind: "too_long" },
    ]);
    // A name allows C1 characters (MountName excludes only C0 and DEL).
    expect(checkMountDraft({ ...mountDraft(saved), name: "Karte\u0085" })).toEqual([]);
    expect(checkMountDraft({ ...mountDraft(saved), name: "Karte\u0007" })).toEqual([
      { field: "name", kind: "control" },
    ]);
  });

  it("creates with every field and updates only what changed", () => {
    expect(mountCreate({ ...mountDraft(saved), name: "  Maps  " }).name).toBe("Maps");
    expect(mountUpdate(saved, mountDraft(saved))).toBeUndefined();
    expect(
      mountUpdate(saved, { ...mountDraft(saved), readOnly: false, nodeIds: ["node_1"] }),
    ).toEqual({ read_only: false, node_ids: ["node_1"] });
    // The same set in another order is no change.
    const two = { ...saved, egg_ids: ["egg_a", "egg_b"] };
    expect(mountUpdate(two, { ...mountDraft(two), eggIds: ["egg_b", "egg_a"] })).toBeUndefined();
  });

  it("warns before narrowing the restrictions or clearing user_mountable", () => {
    expect(narrowsAssignments(saved, mountDraft(saved))).toBe(false);
    expect(narrowsAssignments(saved, { ...mountDraft(saved), nodeIds: ["node_1"] })).toBe(true);
    expect(narrowsAssignments(saved, { ...mountDraft(saved), eggIds: [] })).toBe(false);
    expect(
      narrowsAssignments(saved, {
        ...mountDraft(saved),
        eggIds: ["egg_01jd0000000000000000000009"],
      }),
    ).toBe(true);
    expect(narrowsAssignments(saved, { ...mountDraft(saved), userMountable: false })).toBe(true);
  });
});

describe("the text of mount_invalid (SPEC-0017 D6)", () => {
  // Task: TASK-0677 AC-02
  it.each([
    ["en", en, /must not overlap/],
    ["de", de, /dürfen sich nicht überschneiden/],
  ] as const)("names the paths that no mount can have (%s)", (locale, messages, overlap) => {
    const text = problemMessage(
      setupI18n({ locale, messages: { [locale]: messages } }),
      "mount_invalid",
    );
    for (const path of ["/etc", "/home", "/home/container", "/proc", "/sys", "/dev", "/tmp"]) {
      expect(text.split(/[\s,.]+/)).toContain(path);
    }
    expect(text).toMatch(/ \/, /);
    expect(text).toMatch(overlap);
    expect(text).not.toContain("/mnt");
  });
});
