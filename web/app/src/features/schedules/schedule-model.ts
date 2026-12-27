// Shared, UI-free rules of the SPEC-0007 schedules page (TASK-0065): query
// keys, the action permission of each task (D5, D60, D63), the client-side
// bounds of D3/D4 and the drafts of the task editor. There is no cron
// evaluation here: the next runs always come from the API (D42).
import type { Permission } from "@halvo/permissions";
import type { Schemas } from "@/lib/api";

export type Schedule = Schemas["Schedule"];
export type ScheduleTask = Schemas["Task"];
export type TaskCreate = Schemas["TaskCreate"];
export type ScheduleRun = Schemas["ScheduleRun"];
export type ScheduleRunState = Schemas["ScheduleRunState"];
export type ScheduleRunStep = Schemas["ScheduleRunStep"];
export type CronPreview = Schemas["CronPreview"];
export type TaskAction = ScheduleTask["action"];
export type PowerAction = Schemas["TaskPowerPayload"]["power"];

/** D3: name 1–191 characters, at most 20 schedules per server and 10 tasks per schedule. */
export const SCHEDULE_NAME_MAX = 191;
export const SCHEDULES_MAX = 20;
export const TASKS_MAX = 10;
/** D4: offsets 0–900 s, a console line of at most 1 024 UTF-8 bytes. */
export const OFFSET_MAX = 900;
export const COMMAND_BYTES_MAX = 1024;
/** TASK-0622: 1–20 literal server-root-relative paths of at most 512 characters. */
export const DELETE_PATHS_MAX = 20;
export const DELETE_PATH_CHARS_MAX = 512;
const DELETE_PATH_SEGMENTS_MAX = 64;
const DELETE_SEGMENT_BYTES_MAX = 255;
/** D54: the whole expression is at most 640 bytes. */
export const CRON_BYTES_MAX = 640;
/** Polling while a run is queued, waiting or running, or a run is due. */
export const SCHEDULE_POLL_MS = 3_000;
/**
 * Bounded refresh of a mounted, idle schedule view: automatic runs and an
 * authority-loss pause (D9) happen without the user, and there is no event
 * stream for schedules, so an open page re-reads at most this often.
 */
export const SCHEDULE_IDLE_POLL_MS = 30_000;
/** The cron preview waits for the typing to pause (D42: ≤ 30 previews per minute). */
export const PREVIEW_DEBOUNCE_MS = 500;

export const scheduleKeys = {
  all: ["schedules"] as const,
  server: (serverId: string) => [...scheduleKeys.all, "server", serverId] as const,
  runs: (serverId: string, scheduleId: string) =>
    [...scheduleKeys.server(serverId), "runs", scheduleId] as const,
  preview: (cron: string, timezone: string) => ["cron-preview", cron, timezone] as const,
};

export const TASK_ACTIONS: readonly TaskAction[] = ["command", "power", "backup", "delete_files"];
export const POWER_ACTIONS: readonly PowerAction[] = ["start", "stop", "restart", "kill"];

/** D5: kill needs the stop permission. */
export function powerPermission(power: PowerAction): Permission {
  switch (power) {
    case "start":
      return "server.power.start";
    case "stop":
    case "kill":
      return "server.power.stop";
    case "restart":
      return "server.power.restart";
  }
}

/** The permission a task needs besides `server.schedules.*` (D5). */
export function taskPermission(task: Pick<ScheduleTask, "action" | "payload">): Permission {
  switch (task.action) {
    case "power":
      return "power" in task.payload ? powerPermission(task.payload.power) : "server.power.start";
    case "command":
      return "server.console.command";
    case "backup":
      return "server.backups.create";
    case "delete_files":
      return "server.files.delete";
  }
}

/** The tasks whose action permission the caller lacks (D60, D63: every task counts). */
export function tasksWithoutPermission<T extends Pick<ScheduleTask, "action" | "payload">>(
  tasks: readonly T[],
  holds: (permission: Permission) => boolean,
): T[] {
  return tasks.filter((task) => !holds(taskPermission(task)));
}

export function isRunActive(state: ScheduleRunState | null | undefined): boolean {
  return state === "queued" || state === "waiting" || state === "running";
}

/**
 * The refresh interval of the schedule list: fast while a run is active or an
 * active schedule's next run (from the API) is due within one idle interval,
 * else the bounded idle refresh. Display timing only; no cron evaluation.
 */
export function scheduleListInterval(
  schedules: readonly Pick<Schedule, "active" | "next_run_at" | "last_run_state">[] | undefined,
  now: number,
): number {
  if (schedules === undefined) return SCHEDULE_IDLE_POLL_MS;
  const busy = schedules.some(
    (schedule) =>
      isRunActive(schedule.last_run_state) ||
      (schedule.active &&
        schedule.next_run_at !== null &&
        Date.parse(schedule.next_run_at) - now <= SCHEDULE_IDLE_POLL_MS),
  );
  return busy ? SCHEDULE_POLL_MS : SCHEDULE_IDLE_POLL_MS;
}

/** The refresh interval of an open run history: fast while a run is active. */
export function runHistoryInterval(
  runs: readonly Pick<ScheduleRun, "state">[] | undefined,
): number {
  return runs?.some((run) => isRunActive(run.state)) === true
    ? SCHEDULE_POLL_MS
    : SCHEDULE_IDLE_POLL_MS;
}

/** One task row of the editor; `key` keeps React rows stable while reordering. */
export interface TaskDraft {
  key: string;
  action: TaskAction;
  power: PowerAction;
  command: string;
  ignored: string;
  /** The paths as typed, one per line. */
  deleteFiles: string;
  offset: string;
  continueOnFailure: boolean;
}

let draftCounter = 0;
function nextKey(): string {
  draftCounter += 1;
  return `task-${draftCounter}`;
}

export function emptyDraft(action: TaskAction = "command"): TaskDraft {
  return {
    key: nextKey(),
    action,
    power: "restart",
    command: "",
    ignored: "",
    deleteFiles: "",
    offset: "0",
    continueOnFailure: false,
  };
}

export function draftFromTask(task: ScheduleTask): TaskDraft {
  const draft = emptyDraft(task.action);
  if ("power" in task.payload) draft.power = task.payload.power;
  if ("command" in task.payload) draft.command = task.payload.command;
  if ("backup" in task.payload) draft.ignored = (task.payload.backup.ignored ?? []).join("\n");
  if ("delete_files" in task.payload) draft.deleteFiles = task.payload.delete_files.join("\n");
  draft.offset = String(task.offset_seconds);
  draft.continueOnFailure = task.continue_on_failure;
  return draft;
}

/** The payload a draft stands for (its action decides which field counts). */
export function draftPayload(draft: TaskDraft, ignored: string[]): ScheduleTask["payload"] {
  switch (draft.action) {
    case "power":
      return { power: draft.power };
    case "command":
      return { command: draft.command };
    case "backup":
      return { backup: ignored.length > 0 ? { ignored } : {} };
    case "delete_files":
      return { delete_files: parseDeletePaths(draft.deleteFiles) };
  }
}

export function utf8Length(value: string): number {
  return new TextEncoder().encode(value).length;
}

// C0 controls, DEL and C1 controls (D4: no control characters, the daemon adds the newline).
function isControl(char: string): boolean {
  const code = char.codePointAt(0) ?? 0;
  return code <= 0x1f || (code >= 0x7f && code <= 0x9f);
}

export type CommandProblem = "empty" | "too_long" | "control" | undefined;

export function checkCommand(command: string): CommandProblem {
  if (command.trim() === "") return "empty";
  if (utf8Length(command) > COMMAND_BYTES_MAX) return "too_long";
  if ([...command].some(isControl)) return "control";
  return undefined;
}

/**
 * One path per line; blank lines are dropped. The rest of a line stays as it
 * is: a trimmed path would name another file, and a path that does not exist
 * counts as deleted.
 */
export function parseDeletePaths(text: string): string[] {
  return text.split(/\r?\n/).filter((line) => line.trim() !== "");
}

export type DeletePathProblem =
  | "root"
  | "absolute"
  | "dot"
  | "backslash"
  | "control"
  | "too_long"
  | "too_deep"
  | "reserved";

/** The panel's rules for one path of a delete-files task (it checks them again, S-01, S-12). */
export function deletePathProblem(path: string): DeletePathProblem | undefined {
  if (path === "" || path === "." || path === "/") return "root";
  if ([...path].some(isControl)) return "control";
  if (path.includes("\\")) return "backslash";
  if (path.startsWith("/")) return "absolute";
  if ([...path].length > DELETE_PATH_CHARS_MAX) return "too_long";
  const segments = path.split("/");
  if (segments.some((segment) => segment === "" || segment === "." || segment === "..")) {
    return "dot";
  }
  if (segments.length > DELETE_PATH_SEGMENTS_MAX) return "too_deep";
  if (segments[0] === ".halvo-tmp") return "reserved";
  if (segments.some((segment) => utf8Length(segment) > DELETE_SEGMENT_BYTES_MAX)) return "too_long";
  return undefined;
}

export type DeletePathsProblem =
  | { kind: "empty" }
  | { kind: "too_many" }
  | { kind: DeletePathProblem | "space" | "duplicate"; line: number };

/**
 * The first problem of a list; `line` counts the paths, without blank lines.
 * The panel accepts a space at the start or end of a path. In a `typed` list
 * it is nearly always a slip that makes the task delete nothing.
 */
export function checkDeletePaths(
  paths: readonly string[],
  typed = true,
): DeletePathsProblem | undefined {
  if (paths.length === 0) return { kind: "empty" };
  if (paths.length > DELETE_PATHS_MAX) return { kind: "too_many" };
  for (const [index, path] of paths.entries()) {
    const problem = deletePathProblem(path);
    if (problem !== undefined) return { kind: problem, line: index + 1 };
    if (typed && path !== path.trim()) return { kind: "space", line: index + 1 };
    if (paths.indexOf(path) !== index) return { kind: "duplicate", line: index + 1 };
  }
  return undefined;
}

/** What a run proves about each path of a delete-files task. */
export type DeletePathOutcome = "gone" | "untouched" | "running" | "unknown";

/**
 * The node reports one result for the whole step. A successful step proves
 * that no path is left; a failed one stops somewhere in the list, so it says
 * nothing about a single path, except when it never reached the node.
 */
export function deletePathOutcome(
  step: Pick<ScheduleRunStep, "state" | "error_type">,
): DeletePathOutcome {
  switch (step.state) {
    case "succeeded":
      return "gone";
    case "running":
      return "running";
    case "pending":
    case "waiting":
    case "skipped":
    case "skipped_deleted":
      return "untouched";
    case "failed":
      return NEVER_SENT.has(step.error_type ?? "") ? "untouched" : "unknown";
    case "uncertain":
    case "timed_out":
      return "unknown";
  }
}

const NEVER_SENT: ReadonlySet<string> = new Set([
  "urn:halvo:problem:feature_unavailable",
  "urn:halvo:problem:schedule_authority_lost",
]);

/**
 * How long before a run the schedule must have been saved for its tasks to be
 * the ones that ran: `updated_at` is taken before the save is committed.
 */
const SETTLED_BEFORE_RUN_MS = 60_000;

/**
 * The paths a step of `run` worked on, or undefined when the run cannot tell.
 * The panel copies the tasks when it creates the run, but reports neither the
 * copy nor that moment; `started_at` is up to 15 minutes later, after the
 * wait of the first task. It never creates a run before `scheduled_for`, so
 * the schedule's own task counts only when it was saved well before that. A
 * manual run has no such time and never names paths.
 */
export function deletedPathsOf(
  schedule: Pick<Schedule, "tasks" | "updated_at">,
  run: Pick<ScheduleRun, "scheduled_for">,
  sequence: number,
): string[] | undefined {
  if (run.scheduled_for === null) return undefined;
  const settled = Date.parse(run.scheduled_for) - Date.parse(schedule.updated_at);
  if (!(settled >= SETTLED_BEFORE_RUN_MS)) return undefined;
  const task = schedule.tasks.find((candidate) => candidate.sequence === sequence);
  return task !== undefined && "delete_files" in task.payload
    ? task.payload.delete_files
    : undefined;
}

/** An offset field: a whole number of seconds from 0 to 900, else undefined. */
export function parseOffset(raw: string): number | undefined {
  const trimmed = raw.trim();
  if (!/^\d+$/.test(trimmed)) return undefined;
  const value = Number(trimmed);
  return value <= OFFSET_MAX ? value : undefined;
}

/** Presets of the cron editor; "custom" is any other expression. */
export const CRON_PRESETS = [
  { id: "every-minute", cron: "* * * * *" },
  { id: "every-5-minutes", cron: "*/5 * * * *" },
  { id: "every-15-minutes", cron: "*/15 * * * *" },
  { id: "hourly", cron: "0 * * * *" },
  { id: "daily", cron: "0 4 * * *" },
  { id: "weekly", cron: "0 4 * * 1" },
  { id: "monthly", cron: "0 4 1 * *" },
] as const;

export type CronPresetId = (typeof CRON_PRESETS)[number]["id"] | "custom";

/** The preset an expression matches exactly (whitespace-normalized), else "custom". */
export function presetOf(cron: string): CronPresetId {
  const normalized = cron.trim().split(/\s+/).join(" ");
  return CRON_PRESETS.find((preset) => preset.cron === normalized)?.id ?? "custom";
}

/** The IANA zones the browser knows, plus UTC and `current` when they are missing. */
export function timeZones(current?: string): string[] {
  let zones: string[] = [];
  try {
    zones = Intl.supportedValuesOf("timeZone");
  } catch {
    zones = [];
  }
  const set = new Set(zones);
  set.add("UTC");
  if (current !== undefined && current !== "") set.add(current);
  return [...set].sort((a, b) => a.localeCompare(b, "en"));
}

/** The browser's zone, or UTC when it cannot tell. */
export function browserTimeZone(): string {
  try {
    const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
    return zone === undefined || zone === "" ? "UTC" : zone;
  } catch {
    return "UTC";
  }
}

/** An instant formatted in a zone (display only; the instant itself comes from the API). */
export function formatInZone(
  iso: string,
  timeZone: string,
  locale: string,
  /** TASK-0311: day, month and time only, for a table cell. */
  compact = false,
): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return iso;
  // dateStyle/timeStyle cannot be combined with timeZoneName, so the parts are listed.
  const parts = compact
    ? ({ month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" } as const)
    : ({
        year: "numeric",
        month: "short",
        day: "numeric",
        weekday: "short",
        hour: "2-digit",
        minute: "2-digit",
      } as const);
  try {
    return new Intl.DateTimeFormat(locale, { ...parts, timeZone, timeZoneName: "short" }).format(
      date,
    );
  } catch {
    return new Intl.DateTimeFormat(locale, { ...parts, timeZoneName: "short" }).format(date);
  }
}
