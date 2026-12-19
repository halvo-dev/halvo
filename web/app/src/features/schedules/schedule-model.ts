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

export const TASK_ACTIONS: readonly TaskAction[] = ["command", "power", "backup"];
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
  deleteFiles: string[];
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
    deleteFiles: [],
    offset: "0",
    continueOnFailure: false,
  };
}

export function draftFromTask(task: ScheduleTask): TaskDraft {
  const draft = emptyDraft(task.action);
  if ("power" in task.payload) draft.power = task.payload.power;
  if ("command" in task.payload) draft.command = task.payload.command;
  if ("backup" in task.payload) draft.ignored = (task.payload.backup.ignored ?? []).join("\n");
  if ("delete_files" in task.payload) draft.deleteFiles = task.payload.delete_files;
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
      return { delete_files: draft.deleteFiles };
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
