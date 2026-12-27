// Reading an exported schedule file (`halvo.schedule.v1`). The file is
// untrusted: its size is checked before it is read, every member is checked by
// name and type, and what is sent to the panel is built from the checked
// values, so the preview shows exactly what would be saved. Nothing of the file
// is dropped silently: an unknown member is an issue like a wrong value.

import {
  OFFSET_MAX,
  POWER_ACTIONS,
  type PowerAction,
  TASK_ACTIONS,
  TASKS_MAX,
  type TaskAction,
  type TaskCreate,
  utf8Length,
} from "@/features/schedules/schedule-model";
import type { Schemas } from "@/lib/api";

export type ScheduleDocument = Schemas["ScheduleDocument"];

export const SCHEDULE_FORMAT = "halvo.schedule.v1";
/** Read at most this much: an indented file is larger than the request it becomes. */
export const IMPORT_FILE_BYTES_MAX = 256 * 1024;
/** The panel's limit for the request body. */
export const IMPORT_BODY_BYTES_MAX = 64 * 1024;

/** `pointer` is the JSON pointer inside the document, as the panel reports it. */
export interface ImportIssue {
  pointer: string;
  kind: "missing" | "type" | "unknown" | "value";
}

/** One task of the file; `payload` is absent when it cannot be read. */
export interface ImportedTask {
  pointer: string;
  sequence: number | undefined;
  action: TaskAction | undefined;
  payload: TaskCreate["payload"] | undefined;
  offset: number | undefined;
  continueOnFailure: boolean;
}

export interface ImportedSchedule {
  name: string | undefined;
  cron: string | undefined;
  timezone: string | undefined;
  active: boolean;
  onlyWhenOnline: boolean;
  tasks: ImportedTask[];
}

export type ImportResult =
  | { kind: "refused"; reason: "json" | "not_schedule" | "format" | "too_large" }
  | { kind: "read"; schedule: ImportedSchedule; issues: ImportIssue[] };

type Members = Record<string, unknown>;

function isMembers(value: unknown): value is Members {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/** One step of a JSON pointer (RFC 6901). */
function escapeStep(step: string): string {
  return step.replaceAll("~", "~0").replaceAll("/", "~1");
}

class Reader {
  readonly issues: ImportIssue[] = [];

  add(pointer: string, kind: ImportIssue["kind"]) {
    this.issues.push({ pointer, kind });
  }

  only(pointer: string, value: Members, ...known: string[]) {
    for (const key of Object.keys(value)) {
      if (!known.includes(key)) this.add(`${pointer}/${escapeStep(key)}`, "unknown");
    }
  }

  /** A member of type `string`; undefined, with an issue, when it is missing or of another type. */
  text(pointer: string, value: Members, key: string): string | undefined {
    const found = value[key];
    if (typeof found === "string") return found;
    this.add(`${pointer}/${key}`, found === undefined ? "missing" : "type");
    return undefined;
  }

  flag(pointer: string, value: Members, key: string, fallback: boolean): boolean {
    const found = value[key];
    if (found === undefined) return fallback;
    if (typeof found === "boolean") return found;
    this.add(`${pointer}/${key}`, "type");
    return fallback;
  }

  whole(
    pointer: string,
    value: Members,
    key: string,
    [min, max]: readonly [number, number],
    fallback?: number,
  ): number | undefined {
    const found = value[key];
    if (found === undefined && fallback !== undefined) return fallback;
    if (typeof found === "number" && Number.isInteger(found) && found >= min && found <= max) {
      return found;
    }
    this.add(
      `${pointer}/${key}`,
      found === undefined ? "missing" : typeof found === "number" ? "value" : "type",
    );
    return undefined;
  }

  texts(pointer: string, value: unknown): string[] | undefined {
    if (Array.isArray(value) && value.every((entry) => typeof entry === "string")) return value;
    this.add(pointer, value === undefined ? "missing" : "type");
    return undefined;
  }
}

function readPayload(
  read: Reader,
  pointer: string,
  action: TaskAction,
  value: unknown,
): TaskCreate["payload"] | undefined {
  if (!isMembers(value)) {
    read.add(pointer, value === undefined ? "missing" : "type");
    return undefined;
  }
  read.only(pointer, value, action);
  switch (action) {
    case "power": {
      const text = read.text(pointer, value, "power");
      if (text === undefined) return undefined;
      const power = POWER_ACTIONS.find((candidate): candidate is PowerAction => candidate === text);
      if (power === undefined) read.add(`${pointer}/power`, "value");
      return power === undefined ? undefined : { power };
    }
    case "command": {
      const command = read.text(pointer, value, "command");
      return command === undefined ? undefined : { command };
    }
    case "backup": {
      const options = value.backup;
      if (!isMembers(options)) {
        read.add(`${pointer}/backup`, options === undefined ? "missing" : "type");
        return undefined;
      }
      read.only(`${pointer}/backup`, options, "ignored");
      if (options.ignored === undefined) return { backup: {} };
      const ignored = read.texts(`${pointer}/backup/ignored`, options.ignored);
      return ignored === undefined ? undefined : { backup: { ignored } };
    }
    case "delete_files": {
      const paths = read.texts(`${pointer}/delete_files`, value.delete_files);
      return paths === undefined ? undefined : { delete_files: paths };
    }
  }
}

function readTask(read: Reader, pointer: string, value: unknown): ImportedTask {
  const empty: ImportedTask = {
    pointer,
    sequence: undefined,
    action: undefined,
    payload: undefined,
    offset: undefined,
    continueOnFailure: false,
  };
  if (!isMembers(value)) {
    read.add(pointer, "type");
    return empty;
  }
  read.only(
    pointer,
    value,
    "sequence",
    "action",
    "payload",
    "offset_seconds",
    "continue_on_failure",
  );
  const name = read.text(pointer, value, "action");
  const action = TASK_ACTIONS.find((candidate) => candidate === name);
  if (name !== undefined && action === undefined) read.add(`${pointer}/action`, "value");
  return {
    pointer,
    sequence: read.whole(pointer, value, "sequence", [1, TASKS_MAX]),
    action,
    payload:
      action === undefined
        ? undefined
        : readPayload(read, `${pointer}/payload`, action, value.payload),
    offset: read.whole(pointer, value, "offset_seconds", [0, OFFSET_MAX], 0),
    continueOnFailure: read.flag(pointer, value, "continue_on_failure", false),
  };
}

/** Reads the text of a file; the limits of names, commands and paths are the preview's job. */
export function readScheduleDocument(text: string): ImportResult {
  if (utf8Length(text) > IMPORT_FILE_BYTES_MAX) return { kind: "refused", reason: "too_large" };
  let root: unknown;
  try {
    root = JSON.parse(text);
  } catch {
    // Also what a file nested too deeply for the browser ends in.
    return { kind: "refused", reason: "json" };
  }
  if (!isMembers(root) || root.format === undefined) {
    return { kind: "refused", reason: "not_schedule" };
  }
  if (root.format !== SCHEDULE_FORMAT) return { kind: "refused", reason: "format" };
  const value = root.schedule;
  if (!isMembers(value)) return { kind: "refused", reason: "not_schedule" };

  const read = new Reader();
  read.only("", root, "format", "schedule");
  const at = "/schedule";
  read.only(at, value, "name", "cron", "timezone", "active", "only_when_online", "tasks");
  let tasks: ImportedTask[] = [];
  if (value.tasks !== undefined && !Array.isArray(value.tasks)) {
    read.add(`${at}/tasks`, "type");
  } else if (Array.isArray(value.tasks)) {
    // A longer list is refused as a whole; its first tasks are enough for the preview.
    if (value.tasks.length > TASKS_MAX) read.add(`${at}/tasks`, "value");
    tasks = value.tasks
      .slice(0, TASKS_MAX)
      .map((task, index) => readTask(read, `${at}/tasks/${index}`, task));
  }
  const seen = new Set<number>();
  for (const task of tasks) {
    if (task.sequence === undefined) continue;
    if (seen.has(task.sequence)) read.add(`${task.pointer}/sequence`, "value");
    seen.add(task.sequence);
  }
  return {
    kind: "read",
    schedule: {
      name: read.text(at, value, "name"),
      cron: read.text(at, value, "cron"),
      timezone: value.timezone === undefined ? "UTC" : read.text(at, value, "timezone"),
      active: read.flag(at, value, "active", true),
      onlyWhenOnline: read.flag(at, value, "only_when_online", false),
      tasks,
    },
    issues: read.issues,
  };
}

/** The request for a file without issues; undefined while a value is missing. */
export function importDocument(schedule: ImportedSchedule): ScheduleDocument | undefined {
  const { name, cron, timezone } = schedule;
  if (name === undefined || cron === undefined || timezone === undefined) return undefined;
  const tasks: TaskCreate[] = [];
  for (const task of schedule.tasks) {
    if (
      task.sequence === undefined ||
      task.action === undefined ||
      task.payload === undefined ||
      task.offset === undefined
    ) {
      return undefined;
    }
    tasks.push({
      sequence: task.sequence,
      action: task.action,
      payload: task.payload,
      offset_seconds: task.offset,
      continue_on_failure: task.continueOnFailure,
    } as TaskCreate);
  }
  return {
    format: SCHEDULE_FORMAT,
    schedule: {
      name,
      cron,
      timezone,
      active: schedule.active,
      only_when_online: schedule.onlyWhenOnline,
      tasks,
    },
  };
}

/** The file name of an export: letters and digits of the schedule's name, never a path. */
export function exportFileName(name: string): string {
  const slug = name
    .normalize("NFKD")
    .replace(/\p{M}+/gu, "")
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 60);
  return `schedule-${slug === "" ? "export" : slug}.json`;
}
