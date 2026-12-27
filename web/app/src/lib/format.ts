import { directionOf } from "@/lib/i18n";

// SPEC-0013 D16 (TASK-0125): every date and time of the app is shown in the
// account's time zone (`Account.timezone`), not the browser's. The app shell
// sets it from the account before the first page renders and again when the
// account changes; signed out (or before the account is known) the browser's
// zone applies. Schedules keep their own zone (schedule-model.ts).
let displayTimeZone: string | undefined;
const timeZoneListeners = new Set<() => void>();

/** Whether `Intl` knows `zone` as an IANA time zone. */
export function isKnownTimeZone(zone: string): boolean {
  if (zone === "") return false;
  try {
    new Intl.DateTimeFormat("en", { timeZone: zone });
    return true;
  } catch {
    return false;
  }
}

/**
 * Sets the zone of every date shown from now on; `undefined` or a zone `Intl`
 * does not know falls back to the browser's zone.
 */
export function setDisplayTimeZone(zone: string | undefined): void {
  const next = zone !== undefined && isKnownTimeZone(zone) ? zone : undefined;
  if (next === displayTimeZone) return;
  displayTimeZone = next;
  for (const listener of timeZoneListeners) listener();
}

/** The account's zone in use, or `undefined` for the browser's zone. */
export function getDisplayTimeZone(): string | undefined {
  return displayTimeZone;
}

/** For `useSyncExternalStore`: notified when the display zone changes. */
export function subscribeDisplayTimeZone(listener: () => void): () => void {
  timeZoneListeners.add(listener);
  return () => timeZoneListeners.delete(listener);
}

/**
 * Date and time in the user's locale and time zone (05 §3 Units, SPEC-0013
 * D16): the one date formatter of the app. `timeZone` defaults to the
 * account's zone.
 */
export function formatDateTime(
  iso: string,
  locale: string,
  timeZone: string | undefined = displayTimeZone,
): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return iso;
  return new Intl.DateTimeFormat(locale, {
    dateStyle: "medium",
    timeStyle: "medium",
    ...(timeZone !== undefined ? { timeZone } : {}),
  }).format(date);
}

/** A moment to the minute, e.g. "24 Nov 2026, 14:05": where the day alone says too little. */
export function formatDateMinute(iso: string, locale: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return iso;
  return new Intl.DateTimeFormat(locale, {
    dateStyle: "medium",
    timeStyle: "short",
    ...(displayTimeZone !== undefined ? { timeZone: displayTimeZone } : {}),
  }).format(date);
}

/** A wait in whole seconds or minutes, e.g. "45 seconds" or "3 minutes". */
export function formatWait(seconds: number, locale: string): string {
  if (seconds < 120) {
    return new Intl.NumberFormat(locale, {
      style: "unit",
      unit: "second",
      unitDisplay: "long",
    }).format(Math.max(1, Math.ceil(seconds)));
  }
  return new Intl.NumberFormat(locale, {
    style: "unit",
    unit: "minute",
    unitDisplay: "long",
  }).format(Math.ceil(seconds / 60));
}

const BINARY_LABELS = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"] as const;
const DECIMAL_LABELS = ["B", "kB", "MB", "GB", "TB", "PB"] as const;

export type UnitSystem = "binary" | "decimal";

// SPEC-0014 D40, SPEC-0013 D25(18): this file and internal/shared/units are
// the only producers of unit text. The account's AccountPreferences.units
// wins; null follows the instance's app.units (TASK-0137), and binary is the
// default when neither is known.
let accountUnits: UnitSystem | undefined;
let instanceUnits: UnitSystem | undefined;
let unitSystem: UnitSystem = "binary";
const unitListeners = new Set<() => void>();

function asUnitSystem(system: unknown): UnitSystem | undefined {
  return system === "decimal" || system === "binary" ? system : undefined;
}

function applyUnitSystem(): void {
  const next = accountUnits ?? instanceUnits ?? "binary";
  if (next === unitSystem) return;
  unitSystem = next;
  for (const listener of unitListeners) listener();
}

/**
 * Sets the account's unit choice (`AccountPreferences.units`); `null` or
 * `undefined` follows the instance's `app.units`, then binary.
 */
export function setUnitSystem(system: UnitSystem | null | undefined): void {
  accountUnits = asUnitSystem(system);
  applyUnitSystem();
}

/** Sets the instance's `app.units` as far as the SPA can read it (`undefined`: unknown). */
export function setInstanceUnitSystem(system: UnitSystem | null | undefined): void {
  instanceUnits = asUnitSystem(system);
  applyUnitSystem();
}

/** The unit system in force: the account's choice, else the instance's, else binary. */
export function getUnitSystem(): UnitSystem {
  return unitSystem;
}

/** For `useSyncExternalStore`: notified when the unit system in force changes. */
export function subscribeUnitSystem(listener: () => void): () => void {
  unitListeners.add(listener);
  return () => unitListeners.delete(listener);
}

/**
 * TASK-0676: in right-to-left text the unit would jump before its number, so
 * the invisible isolates (LRI, PDI) keep "6 GiB" in order, also in a sentence.
 */
function leftToRight(text: string, locale: string): string {
  return directionOf(locale) === "rtl" ? `\u2066${text}\u2069` : text;
}

/**
 * The one byte formatter of the app (05 §3 Units): binary units (KiB, MiB,
 * …), which match the MiB limits of servers, or decimal ones (kB, MB, …) by
 * the account's choice. Whole bytes below one step, else one fraction digit.
 */
export function formatBytes(
  bytes: number,
  locale: string,
  system: UnitSystem = unitSystem,
): string {
  if (!Number.isFinite(bytes) || bytes < 0) return String(bytes);
  const labels = system === "decimal" ? DECIMAL_LABELS : BINARY_LABELS;
  const step = system === "decimal" ? 1000 : 1024;
  let value = bytes;
  let unit = 0;
  while (value >= step && unit < labels.length - 1) {
    value /= step;
    unit += 1;
  }
  const number = new Intl.NumberFormat(locale, {
    maximumFractionDigits: unit === 0 ? 0 : 1,
  }).format(value);
  const size = `${number} ${labels[unit] ?? "B"}`;
  return leftToRight(size, locale);
}

/** What is used of a total, e.g. "6 GiB / 20 GiB". */
export function formatBytesOf(
  used: number,
  total: number,
  locale: string,
  system: UnitSystem = unitSystem,
): string {
  return leftToRight(
    `${formatBytes(used, locale, system)} / ${formatBytes(total, locale, system)}`,
    locale,
  );
}

/** A transfer rate in bytes per second, e.g. "1.5 MiB/s" (SPEC-0014 D22 network charts). */
export function formatByteRate(
  bytesPerSecond: number,
  locale: string,
  system: UnitSystem = unitSystem,
): string {
  return `${formatBytes(Math.round(bytesPerSecond), locale, system)}/s`;
}

/** A size given in MiB (limits are stored in MiB, SPEC-0014 D40). */
export function formatMiB(mib: number, locale: string, system: UnitSystem = unitSystem): string {
  return formatBytes(mib * 1024 * 1024, locale, system);
}

/**
 * The units of inputs whose values are stored in that unit (limits in MiB,
 * backup sizes in GiB, rates in KiB/s): always binary, because the number
 * entered is one; shown in labels and hints.
 */
export const inputUnits = {
  mib: () => "MiB",
  gib: () => "GiB",
  kibPerSecond: () => "KiB/s",
} as const;

interface WallTime {
  year: number;
  month: number;
  day: number;
  hour: number;
  minute: number;
  second: number;
}

/** The wall-clock time of `ms` in `timeZone` (the browser's zone when undefined). */
function wallTime(ms: number, timeZone: string | undefined): WallTime {
  const parts = new Intl.DateTimeFormat("en-US", {
    ...(timeZone !== undefined ? { timeZone } : {}),
    hourCycle: "h23",
    year: "numeric",
    month: "numeric",
    day: "numeric",
    hour: "numeric",
    minute: "numeric",
    second: "numeric",
    era: "short",
  }).formatToParts(new Date(ms));
  const part = (type: Intl.DateTimeFormatPartTypes) =>
    Number(parts.find((candidate) => candidate.type === type)?.value ?? "0");
  const era = parts.find((candidate) => candidate.type === "era")?.value;
  const year = part("year");
  return {
    // Years before 1 CE count down in the "BC" era.
    year: era === "BC" || era === "B" ? 1 - year : year,
    month: part("month"),
    day: part("day"),
    hour: part("hour"),
    minute: part("minute"),
    second: part("second"),
  };
}

const DAY_MS = 86_400_000;

const pad = (value: number, length = 2) => String(value).padStart(length, "0");

/**
 * An ISO time as the value of a `datetime-local` input (minutes) in the
 * account's zone (SPEC-0013 D16); "" for no or an invalid time.
 */
export function toZonedInputValue(
  iso: string | null | undefined,
  timeZone: string | undefined = displayTimeZone,
): string {
  if (iso === null || iso === undefined) return "";
  const ms = new Date(iso).getTime();
  if (Number.isNaN(ms)) return "";
  const wall = wallTime(ms, timeZone);
  return `${pad(wall.year, 4)}-${pad(wall.month)}-${pad(wall.day)}T${pad(wall.hour)}:${pad(wall.minute)}`;
}

const INPUT_VALUE = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2})(?:\.\d+)?)?$/;

/**
 * A `datetime-local` value read as a wall-clock time in the account's zone,
 * as milliseconds since the epoch; `undefined` for an empty or malformed
 * value. A time skipped by a daylight-saving change resolves to the instant
 * after the gap, an ambiguous one to its first occurrence.
 */
export function fromZonedInputValue(
  value: string,
  timeZone: string | undefined = displayTimeZone,
): number | undefined {
  const match = INPUT_VALUE.exec(value);
  if (match === null) return undefined;
  const [year, month, day, hour, minute, second] = match
    .slice(1, 7)
    .map((part) => Number(part ?? "0")) as [number, number, number, number, number, number];
  if (timeZone === undefined) {
    const local = new Date(year, month - 1, day, hour, minute, second);
    local.setFullYear(year);
    return Number.isNaN(local.getTime()) ? undefined : local.getTime();
  }
  const asUtc = (wall: WallTime) => {
    const date = new Date(
      Date.UTC(wall.year, wall.month - 1, wall.day, wall.hour, wall.minute, wall.second),
    );
    date.setUTCFullYear(wall.year);
    return date.getTime();
  };
  const target = asUtc({ year, month, day, hour, minute, second });
  if (Number.isNaN(target)) return undefined;
  // The zone's offsets a day before and after: one instant is valid normally,
  // two in a repeated hour (the first is taken), none in a skipped hour (the
  // one with the earlier offset lies after the gap).
  const offsetAt = (ms: number) => asUtc(wallTime(ms, timeZone)) - ms;
  const before = target - offsetAt(target - DAY_MS);
  const after = target - offsetAt(target + DAY_MS);
  const valid = [before, after].filter((ms) => ms + offsetAt(ms) === target);
  return valid.length > 0 ? Math.min(...valid) : before;
}

const MINUTE_MS = 60_000;
const HOUR_MS = 60 * MINUTE_MS;

/** The calendar day of `ms` in `timeZone` as a comparable number (yyyymmdd). */
function dayNumber(ms: number, timeZone: string | undefined): number {
  const wall = wallTime(ms, timeZone);
  return wall.year * 10_000 + wall.month * 100 + wall.day;
}

/** The day before a yyyymmdd day number (calendar arithmetic, no DST guess). */
function previousDay(day: number): number {
  const date = new Date(
    Date.UTC(Math.floor(day / 10_000), (Math.floor(day / 100) % 100) - 1, (day % 100) - 1),
  );
  return date.getUTCFullYear() * 10_000 + (date.getUTCMonth() + 1) * 100 + date.getUTCDate();
}

/**
 * TASK-0438: the one time label of lists (activity, files). Recent moments
 * read relative ("jetzt", "vor 5 Min."), today and yesterday as the day word
 * and the clock time ("heute 14:05", "gestern 11:05"), older ones as a date
 * ("28. Nov.", with the year when it is not this year's). Never seconds; the
 * caller puts the full stamp (`formatDateTime`) into `<time title>`.
 * `withinDay`: the list is already grouped by day (activity timeline), so
 * today's and older moments show only the clock time.
 */
export function formatListTime(
  iso: string,
  locale: string,
  now: number,
  options: { timeZone?: string | undefined; withinDay?: boolean } = {},
): string {
  const ms = new Date(iso).getTime();
  if (Number.isNaN(ms)) return iso;
  const timeZone = "timeZone" in options ? options.timeZone : displayTimeZone;
  const zone = timeZone !== undefined ? { timeZone } : {};
  const elapsed = now - ms;
  const relative = new Intl.RelativeTimeFormat(locale, { numeric: "auto", style: "short" });
  // A clock a few seconds ahead of the browser still reads "now".
  if (elapsed > -MINUTE_MS && elapsed < MINUTE_MS) return relative.format(0, "second");
  if (elapsed > 0 && elapsed < HOUR_MS) {
    return relative.format(-Math.floor(elapsed / MINUTE_MS), "minute");
  }
  const clock = new Intl.DateTimeFormat(locale, { hour: "2-digit", minute: "2-digit", ...zone });
  if (options.withinDay === true) return clock.format(ms);
  const today = dayNumber(now, timeZone);
  const then = dayNumber(ms, timeZone);
  if (then === today || then === previousDay(today)) {
    const word = new Intl.RelativeTimeFormat(locale, { numeric: "auto" }).format(
      then === today ? 0 : -1,
      "day",
    );
    return `${word} ${clock.format(ms)}`;
  }
  const sameYear = Math.floor(today / 10_000) === Math.floor(then / 10_000);
  return new Intl.DateTimeFormat(locale, {
    day: "numeric",
    month: "short",
    ...(sameYear ? {} : { year: "numeric" }),
    ...zone,
  }).format(ms);
}

// A minute clock for `useSyncExternalStore`, so relative labels ("vor 5 Min.")
// move on while a list stays open. One timer for every subscriber.
const minuteListeners = new Set<() => void>();
let minuteTimer: ReturnType<typeof setTimeout> | undefined;
let currentMinute = Math.floor(Date.now() / MINUTE_MS) * MINUTE_MS;

function scheduleMinute(): void {
  minuteTimer = setTimeout(
    () => {
      currentMinute = Math.floor(Date.now() / MINUTE_MS) * MINUTE_MS;
      for (const listener of minuteListeners) listener();
      scheduleMinute();
    },
    MINUTE_MS - (Date.now() % MINUTE_MS),
  );
}

/** For `useSyncExternalStore`: notified at the start of every minute. */
export function subscribeMinute(listener: () => void): () => void {
  minuteListeners.add(listener);
  if (minuteTimer === undefined) scheduleMinute();
  return () => {
    minuteListeners.delete(listener);
    if (minuteListeners.size === 0 && minuteTimer !== undefined) {
      clearTimeout(minuteTimer);
      minuteTimer = undefined;
    }
  };
}

/** The start of the current minute (stable between ticks), in ms since the epoch. */
export function getMinute(): number {
  const now = Math.floor(Date.now() / MINUTE_MS) * MINUTE_MS;
  if (minuteTimer === undefined) currentMinute = now;
  return currentMinute;
}
