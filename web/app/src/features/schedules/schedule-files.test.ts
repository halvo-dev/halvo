// Task: TASK-0589 AC-01, AC-02: the path rules of a delete-files task, what a
// run proves about its paths, and the reader of an exported schedule.
import { describe, expect, it } from "vitest";
import {
  exportFileName,
  IMPORT_FILE_BYTES_MAX,
  importDocument,
  readScheduleDocument,
} from "@/features/schedules/schedule-import";
import {
  checkDeletePaths,
  deletedPathsOf,
  deletePathOutcome,
  deletePathProblem,
  parseDeletePaths,
} from "@/features/schedules/schedule-model";
import { visibleText } from "@/features/schedules/visible-text";
import { makeRun, makeSchedule, makeTask } from "@/mocks/schedule-db-fixtures";

// Task: TASK-0589 AC-01
describe("the paths of a delete-files task", () => {
  it.each([
    "logs/old.log",
    "world_nether",
    ".cache",
    "a b/c d.txt",
    "plugins/*.jar",
    `${"x".repeat(255)}/${"y".repeat(255)}`,
    "sub/.halvo-tmp",
    Array.from({ length: 64 }, () => "d").join("/"),
    "\u{1f600}".repeat(63),
  ])("accepts %j", (path) => {
    expect(deletePathProblem(path)).toBeUndefined();
  });

  it.each([
    ["", "root"],
    [".", "root"],
    ["/", "root"],
    ["/etc/passwd", "absolute"],
    ["../other", "dot"],
    ["logs/../..", "dot"],
    ["./logs", "dot"],
    ["logs//a", "dot"],
    ["logs/", "dot"],
    ["logs\\old", "backslash"],
    ["a\u0000b", "control"],
    ["a\u0085b", "control"],
    ["a".repeat(256), "too_long"],
    ["\u{1f600}".repeat(64), "too_long"],
    [`${"x/".repeat(256)}x`, "too_long"],
    [Array.from({ length: 65 }, () => "d").join("/"), "too_deep"],
    [".halvo-tmp", "reserved"],
    [".halvo-tmp/x", "reserved"],
  ])("refuses %j as %s", (path, problem) => {
    expect(deletePathProblem(path)).toBe(problem);
  });

  it("checks the list: empty, too many, twice, and a space only where it was typed", () => {
    expect(parseDeletePaths("logs/a\r\n\n  \n b \n")).toEqual(["logs/a", " b "]);
    expect(checkDeletePaths([])).toEqual({ kind: "empty" });
    expect(checkDeletePaths(Array.from({ length: 20 }, (_, i) => `f${i}`))).toBeUndefined();
    expect(checkDeletePaths(Array.from({ length: 21 }, (_, i) => `f${i}`))).toEqual({
      kind: "too_many",
    });
    expect(checkDeletePaths(["a", "b", "a"])).toEqual({ kind: "duplicate", line: 3 });
    expect(checkDeletePaths(["a", "b "])).toEqual({ kind: "space", line: 2 });
    expect(checkDeletePaths(["a", "b "], false)).toBeUndefined();
  });

  it("claims a deletion only for a step that succeeded", () => {
    const outcome = (state: Parameters<typeof deletePathOutcome>[0]["state"], error?: string) =>
      deletePathOutcome({
        state,
        error_type: error === undefined ? null : `urn:halvo:problem:${error}`,
      });
    expect(outcome("succeeded")).toBe("gone");
    expect(outcome("running")).toBe("running");
    expect(outcome("pending")).toBe("untouched");
    expect(outcome("skipped")).toBe("untouched");
    expect(outcome("failed", "feature_unavailable")).toBe("untouched");
    expect(outcome("failed", "path_denied")).toBe("unknown");
    expect(outcome("timed_out")).toBe("unknown");
    expect(outcome("uncertain")).toBe("unknown");
  });

  it("names the paths of a run only while the schedule is the one that ran", () => {
    const schedule = makeSchedule({
      updated_at: "2026-11-23T10:00:00Z",
      tasks: [
        makeTask(),
        makeTask({ sequence: 2, action: "delete_files", payload: { delete_files: ["logs/a"] } }),
      ],
    });
    // Its first task waited for ten minutes, so it started long after it was created.
    const run = makeRun({
      scheduled_for: "2026-11-24T03:00:00Z",
      started_at: "2026-11-24T03:10:00Z",
    });
    expect(deletedPathsOf(schedule, run, 2)).toEqual(["logs/a"]);
    expect(deletedPathsOf(schedule, run, 1)).toBeUndefined();
    // Saved during that wait: the run still has the old paths.
    const savedAt = (updated_at: string) => ({ ...schedule, updated_at });
    expect(deletedPathsOf(savedAt("2026-11-24T03:05:00Z"), run, 2)).toBeUndefined();
    // Saved in the last minute before the run: either could have come first.
    expect(deletedPathsOf(savedAt("2026-11-24T02:59:01Z"), run, 2)).toBeUndefined();
    expect(deletedPathsOf(savedAt("2026-11-24T02:59:00Z"), run, 2)).toEqual(["logs/a"]);
    // Nobody can tell when a manual run took its tasks.
    const manual = makeRun({ kind: "manual", scheduled_for: null });
    expect(deletedPathsOf(schedule, manual, 2)).toBeUndefined();
  });
});

// Task: TASK-0589 AC-02
describe("text that must not be overlooked", () => {
  it.each([
    ["*", "*"],
    ["say hello  world", "say hello  world"],
    ["Größe 日本 \u{1f600} \u2764\ufe0f", "Größe 日本 \u{1f600} \u2764\ufe0f"],
    ["a\nb\tc", "a⟨U+000A⟩b⟨U+0009⟩c"],
    ["\u202egnp.exe", "⟨U+202E⟩gnp.exe"],
    [" a  ", "⟨U+0020⟩a⟨U+0020⟩⟨U+0020⟩"],
    [" ", "⟨U+0020⟩"],
    ["a\u00a0b\u3000c", "a⟨U+00A0⟩b⟨U+3000⟩c"],
    ["a\u00adb\u034f\u3164\u2800", "a⟨U+00AD⟩b⟨U+034F⟩⟨U+3164⟩⟨U+2800⟩"],
    ["a\ufe0f\u{e0041}", "a⟨U+FE0F⟩⟨U+E0041⟩"],
    ["a\ud800b", "a⟨U+D800⟩b"],
  ])("%j becomes %j", (text, visible) => {
    expect(visibleText(text)).toBe(visible);
  });
});

const VALID = {
  format: "halvo.schedule.v1",
  schedule: {
    name: "Nightly",
    cron: "0 4 * * *",
    timezone: "Europe/Berlin",
    active: false,
    only_when_online: true,
    tasks: [
      {
        sequence: 2,
        action: "delete_files",
        payload: { delete_files: ["logs/old.log"] },
        offset_seconds: 5,
        continue_on_failure: true,
      },
      { sequence: 1, action: "backup", payload: { backup: { ignored: ["cache/"] } } },
    ],
  },
};

function issuesOf(schedule: Record<string, unknown>, root: Record<string, unknown> = {}) {
  const read = readScheduleDocument(
    JSON.stringify({ ...VALID, ...root, schedule: { ...VALID.schedule, ...schedule } }),
  );
  if (read.kind !== "read") throw new Error(`refused: ${read.reason}`);
  return read.issues;
}

// Task: TASK-0589 AC-02
describe("reading an exported schedule", () => {
  it("builds the request from the values it checked", () => {
    const read = readScheduleDocument(JSON.stringify(VALID));
    if (read.kind !== "read") throw new Error(read.reason);
    expect(read.issues).toEqual([]);
    expect(importDocument(read.schedule)).toEqual({
      ...VALID,
      schedule: {
        ...VALID.schedule,
        tasks: [
          VALID.schedule.tasks[0],
          { ...VALID.schedule.tasks[1], offset_seconds: 0, continue_on_failure: false },
        ],
      },
    });
  });

  it.each([
    ["{", "json"],
    ["[".repeat(100_000), "json"],
    ["[]", "not_schedule"],
    ["null", "not_schedule"],
    ['{"uuid":"x"}', "not_schedule"],
    ['{"format":"halvo.schedule.v1","schedule":[]}', "not_schedule"],
    ['{"format":"halvo.schedule.v2","schedule":{}}', "format"],
    [" ".repeat(IMPORT_FILE_BYTES_MAX + 1), "too_large"],
  ])("refuses a file that is no schedule (%#)", (text, reason) => {
    expect(readScheduleDocument(text)).toEqual({ kind: "refused", reason });
  });

  it("reports unknown members, wrong types and values at their place", () => {
    expect(issuesOf({ "a/b": 1 }, { id: "x" })).toEqual([
      { pointer: "/id", kind: "unknown" },
      { pointer: "/schedule/a~1b", kind: "unknown" },
    ]);
    expect(issuesOf({ name: 5, cron: undefined, active: "yes", tasks: {} })).toEqual([
      { pointer: "/schedule/tasks", kind: "type" },
      { pointer: "/schedule/name", kind: "type" },
      { pointer: "/schedule/cron", kind: "missing" },
      { pointer: "/schedule/active", kind: "type" },
    ]);
    const task = { sequence: 1, action: "command", payload: { command: "say" } };
    const at = "/schedule/tasks/0";
    const cases: [unknown, string, string][] = [
      ["x", at, "type"],
      [{ ...task, id: "tsk" }, `${at}/id`, "unknown"],
      [{ ...task, action: "format_disk" }, `${at}/action`, "value"],
      [{ ...task, sequence: 11 }, `${at}/sequence`, "value"],
      [{ ...task, sequence: 1.5 }, `${at}/sequence`, "value"],
      [{ ...task, offset_seconds: 901 }, `${at}/offset_seconds`, "value"],
      [{ ...task, offset_seconds: "1" }, `${at}/offset_seconds`, "type"],
      [{ ...task, payload: { power: "stop" } }, `${at}/payload/power`, "unknown"],
      [{ ...task, action: "power", payload: { power: "nuke" } }, `${at}/payload/power`, "value"],
      [
        { ...task, action: "delete_files", payload: { delete_files: ["a", 1] } },
        `${at}/payload/delete_files`,
        "type",
      ],
      [
        { ...task, action: "backup", payload: { backup: { ignored: "x" } } },
        `${at}/payload/backup/ignored`,
        "type",
      ],
    ];
    for (const [value, pointer, kind] of cases) {
      expect(issuesOf({ tasks: [value] })).toContainEqual({ pointer, kind });
    }
    expect(issuesOf({ tasks: [task, task] })).toEqual([
      { pointer: "/schedule/tasks/1/sequence", kind: "value" },
    ]);
  });

  it("does not let __proto__ through unseen", () => {
    const text = JSON.stringify(VALID).replace('"schedule":{', '"schedule":{"__proto__":{"x":1},');
    const read = readScheduleDocument(text);
    expect(read.kind === "read" && read.issues).toEqual([
      { pointer: "/schedule/__proto__", kind: "unknown" },
    ]);
  });

  it("reads ten tasks and refuses a longer list as a whole", () => {
    const tasks = Array.from({ length: 11 }, (_, index) => ({
      sequence: index + 1,
      action: "power",
      payload: { power: "stop" },
    }));
    const read = readScheduleDocument(
      JSON.stringify({ ...VALID, schedule: { ...VALID.schedule, tasks } }),
    );
    if (read.kind !== "read") throw new Error(read.reason);
    expect(read.schedule.tasks).toHaveLength(10);
    expect(read.issues).toEqual([{ pointer: "/schedule/tasks", kind: "value" }]);
  });

  it("names the export after the schedule, never as a path", () => {
    expect(exportFileName("Nächtlicher Neustart")).toBe("schedule-nachtlicher-neustart.json");
    expect(exportFileName("../../etc/passwd\u202e")).toBe("schedule-etc-passwd.json");
    expect(exportFileName("夜")).toBe("schedule-export.json");
  });
});
