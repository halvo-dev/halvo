// TASK-0286 (P-01): the pure part of the activity timeline: the category of
// an event (its glyph), day groups in the account's time zone, runs of
// identical events, the event's main subject and the time labels.

import { type ActivityName, activityCatalog } from "@halvo/api-client/activity";
import type { I18n } from "@lingui/core";
import { msg } from "@lingui/core/macro";
import type { AnyActivityEvent } from "@/features/activity/activity-model";

export type ActivityCategory = "power" | "files" | "backup" | "access" | "settings";

export const ACTIVITY_CATEGORIES: readonly ActivityCategory[] = [
  "power",
  "files",
  "backup",
  "access",
  "settings",
];

/** The area an event belongs to, for its glyph and the overview counts. */
export function activityCategory(name: string): ActivityCategory {
  const [scope = "", rest = ""] = name.split(":");
  const resource = rest.split(".")[0] ?? "";
  if (scope === "auth" || scope === "account") return "access";
  if (scope === "server") {
    if (["power", "crashed", "install", "reinstall", "console"].includes(resource)) return "power";
    if (resource === "file" || resource === "sftp") return "files";
    if (resource === "backup") return "backup";
    if (resource === "subuser") return "access";
    return "settings";
  }
  if (scope === "admin") {
    if (resource.startsWith("backup") || resource === "recovery") return "backup";
    if (["user", "role", "api-key", "identity-provider"].includes(resource)) return "access";
    if (resource === "server" && rest.startsWith("server.transfer")) return "power";
    return "settings";
  }
  return "settings";
}

const FAILURE_EVENTS: ReadonlySet<string> = new Set([
  "server:crashed",
  "server:backup.fail",
  "server:backup.restore-fail",
  "auth:login.failed",
  "auth:mfa.failure",
  "auth:api-key.ip-denied",
  "account:passkey.suspect",
  "admin:server.transfer-fail",
  "node:runtime_vulnerable",
]);

/** Whether an event reports a failure or a security warning (drawn in the danger tone). */
export function isFailureEvent(event: Pick<AnyActivityEvent, "event" | "properties">): boolean {
  if (FAILURE_EVENTS.has(event.event)) return true;
  const properties = event.properties as Record<string, unknown>;
  if (
    (event.event === "server:install.finish" || event.event === "server:reinstall.finish") &&
    properties.succeeded === false
  ) {
    return true;
  }
  return (
    event.event === "server:schedule.run" &&
    typeof properties.failed_steps === "number" &&
    properties.failed_steps > 0
  );
}

const catalogSubjects = new Map<string, readonly string[]>(
  activityCatalog.map((entry) => [entry.name, entry.subjects as readonly string[]]),
);

type Subject = AnyActivityEvent["subjects"][number];

/**
 * Events whose sentence is not about their last subject type: "created Lobby"
 * names the server, not the egg it was created from.
 */
const MAIN_TYPES: readonly { match: RegExp; type: Subject["type"] }[] = [
  { match: /^admin:server\./, type: "server" },
  { match: /^admin:(node\.|allocation\.|update\.node-)/, type: "node" },
  { match: /^admin:user\./, type: "user" },
  { match: /^server:database\./, type: "database" },
  { match: /^server:task\./, type: "schedule" },
];

/**
 * The subject an event is about: usually the most specific subject type the
 * catalog lists for it (the last one, e.g. the backup of `[server, backup]`),
 * or the last subject of an event this build does not know.
 */
export function mainSubject(event: AnyActivityEvent): Subject | undefined {
  const main = MAIN_TYPES.find(({ match }) => match.test(event.event));
  const direct = event.subjects.find((subject) => subject.type === main?.type);
  if (direct !== undefined) return direct;
  const types = catalogSubjects.get(event.event as ActivityName);
  if (types !== undefined) {
    for (const type of types.toReversed()) {
      const match = event.subjects.find((subject) => subject.type === type);
      if (match !== undefined) return match;
    }
  }
  return event.subjects.at(-1);
}

/** Properties that differ on every occurrence and must not split a run. */
const VOLATILE_PROPERTIES: ReadonlySet<string> = new Set([
  "command_id",
  "run_id",
  "delivery_id",
  "redelivery_id",
]);

/**
 * Two events with the same key are the same action: same event, same actor,
 * same IP, same subjects, same recorded values. A run never merges events
 * from different actors or IPs, so a collapsed run hides no security fact.
 */
export function runKey(event: AnyActivityEvent): string {
  const properties = Object.entries(event.properties as Record<string, unknown>)
    .filter(([key, value]) => value !== undefined && !VOLATILE_PROPERTIES.has(key))
    .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
  return JSON.stringify([
    event.event,
    event.actor.kind,
    event.actor.id,
    event.actor.name,
    event.ip,
    event.reported_by_node,
    event.subjects.map((subject) => [subject.type, subject.id, subject.name]),
    properties,
  ]);
}

/** A run of identical events (one event when nothing repeats), newest first. */
export interface TimelineRun {
  key: string;
  events: [AnyActivityEvent, ...AnyActivityEvent[]];
}

export interface TimelineDay {
  /** `YYYY-MM-DD` in the display time zone. */
  key: string;
  runs: TimelineRun[];
  count: number;
}

/** Runs shorter than this stay single rows. */
export const MIN_RUN = 3;

const dayKeyFormats = new Map<string, Intl.DateTimeFormat>();

/** The calendar day of a moment in the time zone, as `YYYY-MM-DD`. */
export function dayKey(time: string | number, timeZone: string | undefined): string {
  const cacheKey = timeZone ?? "";
  let format = dayKeyFormats.get(cacheKey);
  if (format === undefined) {
    format = new Intl.DateTimeFormat("en-CA", {
      year: "numeric",
      month: "2-digit",
      day: "2-digit",
      ...(timeZone !== undefined ? { timeZone } : {}),
    });
    dayKeyFormats.set(cacheKey, format);
  }
  return format.format(new Date(time));
}

/**
 * Groups events (newest first, as the panel sends them) by day and collapses
 * runs of at least `MIN_RUN` consecutive identical events within a day.
 */
export function groupTimeline(
  events: readonly AnyActivityEvent[],
  timeZone: string | undefined,
): TimelineDay[] {
  const days: TimelineDay[] = [];
  for (const event of events) {
    const key = dayKey(event.occurred_at, timeZone);
    let day = days.at(-1);
    if (day === undefined || day.key !== key) {
      day = { key, runs: [], count: 0 };
      days.push(day);
    }
    day.count += 1;
    const last = day.runs.at(-1);
    const eventKey = runKey(event);
    if (last !== undefined && last.key === eventKey) last.events.push(event);
    else day.runs.push({ key: eventKey, events: [event] });
  }
  for (const day of days) {
    day.runs = day.runs.flatMap((run) =>
      run.events.length >= MIN_RUN
        ? [run]
        : run.events.map((event) => ({ key: run.key, events: [event] as TimelineRun["events"] })),
    );
  }
  return days;
}

/** Shifts a `YYYY-MM-DD` key by whole days. */
function shiftDay(key: string, days: number): string {
  const [year = 0, month = 1, day = 1] = key.split("-").map(Number);
  const date = new Date(Date.UTC(year, month - 1, day + days));
  return date.toISOString().slice(0, 10);
}

/** "Today", "Yesterday" or a short weekday date ("Mo., 23. Nov."), with the year when it differs. */
export function dayLabel(
  i18n: I18n,
  key: string,
  now: number,
  timeZone: string | undefined,
): string {
  const today = dayKey(now, timeZone);
  if (key === today) return i18n._(msg`Today`);
  if (key === shiftDay(today, -1)) return i18n._(msg`Yesterday`);
  const [year = 0, month = 1, day = 1] = key.split("-").map(Number);
  // Noon UTC of the calendar day, formatted in UTC: the label is the day itself.
  const date = new Date(Date.UTC(year, month - 1, day, 12));
  return new Intl.DateTimeFormat(i18n.locale, {
    weekday: "short",
    day: "numeric",
    month: "short",
    ...(today.slice(0, 4) !== key.slice(0, 4) ? { year: "numeric" } : {}),
    timeZone: "UTC",
  }).format(date);
}

/** The clock time of a moment ("14:05") in the time zone. */
export function clockTime(iso: string, locale: string, timeZone: string | undefined): string {
  return new Intl.DateTimeFormat(locale, {
    hour: "2-digit",
    minute: "2-digit",
    ...(timeZone !== undefined ? { timeZone } : {}),
  }).format(new Date(iso));
}
