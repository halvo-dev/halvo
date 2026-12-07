// Panel log lines (SPEC-0010 D12, D34; T-B07): the redacted JSON records as
// the panel wrote them. TASK-0289 (page audit P-07): each record is parsed on
// the client into the columns of the viewer (time, level, message, request,
// status, duration); every value stays text (never HTML) and the fields the
// viewer has no column for stay readable in the row's details.
import { infiniteQueryOptions, queryOptions } from "@tanstack/react-query";
import { api, type Schemas, unwrap } from "@/lib/api";

export type LogLevel = Schemas["PanelLogLevel"];
export type LogDay = Schemas["PanelLogDay"];

export const LOG_LEVELS: readonly LogLevel[] = ["debug", "info", "warn", "error"];
export const LOG_PAGE_LINES = 500;

export const logKeys = {
  all: ["admin", "logs"] as const,
  days: () => [...logKeys.all, "days"] as const,
  lines: (date: string, level: LogLevel) => [...logKeys.all, "lines", date, level] as const,
};

export const logDaysQueryOptions = queryOptions({
  queryKey: logKeys.days(),
  queryFn: () => unwrap(api.GET("/api/application/logs")),
  retry: false,
});

export function logLinesQueryOptions(date: string, level: LogLevel) {
  return infiniteQueryOptions({
    queryKey: logKeys.lines(date, level),
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/api/application/logs/{date}", {
          params: {
            path: { date },
            query: {
              // debug is every line: no filter.
              ...(level !== "debug" ? { level } : {}),
              limit: LOG_PAGE_LINES,
              ...(pageParam !== undefined ? { cursor: pageParam } : {}),
            },
          },
        }),
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (page) => page.next_cursor ?? undefined,
    retry: false,
  });
}

/** The download of one day as a plain link (D12, D13): the browser streams it, nothing is uploaded. */
export function logDownloadHref(date: string): string {
  return `/api/application/logs/${encodeURIComponent(date)}/download`;
}

/** The UTC day today (the date of the log file names, N7 of TASK-0090). */
export function todayUtc(now: Date = new Date()): string {
  return now.toISOString().slice(0, 10);
}

/**
 * At most this many lines are kept loaded (pages of ≤ 1 MiB each, D24); beyond
 * that the day is read through its download.
 */
export const MAX_LOADED_LINES = 20_000;

/**
 * Bidirectional controls (Unicode bidi embeddings, overrides, isolates and
 * marks) would reorder how a line is displayed, e.g. to spoof an IP address or
 * an actor (slog JSON does not escape them). They are shown as visible
 * `⟨U+XXXX⟩` markers instead; nothing else of the line changes.
 */
const BIDI_CONTROLS = /[\u061C\u200E\u200F\u202A-\u202E\u2066-\u2069]/g;

export function displayLine(line: string): string {
  return line.replace(
    BIDI_CONTROLS,
    (char) => `⟨U+${(char.codePointAt(0) ?? 0).toString(16).toUpperCase().padStart(4, "0")}⟩`,
  );
}

/** The fields of a slog record that have a column of their own. */
const COLUMN_KEYS = new Set([
  "time",
  "level",
  "msg",
  "method",
  "path",
  "status",
  "duration_ms",
  "duration",
]);

/** One loaded line, parsed for the viewer. */
export interface LogRecord {
  /** The position of the line among the loaded lines (stable while pages are appended). */
  index: number;
  /** The line as the panel wrote it. */
  raw: string;
  /** Whether the line is a JSON object (else it is shown as text only). */
  parsed: boolean;
  level?: LogLevel;
  /** The record's timestamp (RFC 3339), if it has a valid one. */
  time?: string;
  /** The message (`msg`); for an unparsed line the line itself. */
  message: string;
  method?: string;
  path?: string;
  status?: number;
  /** The duration in milliseconds (`duration_ms`, or slog's `duration` in nanoseconds). */
  durationMs?: number;
  /** Every other field of the record, in the order the panel wrote them. */
  extra: Record<string, unknown>;
  /** Lower-cased line for the text filter. */
  haystack: string;
}

function levelOf(value: unknown): LogLevel | undefined {
  if (typeof value !== "string") return undefined;
  const level = value.toLowerCase();
  if (level === "warning") return "warn";
  return LOG_LEVELS.find((known) => known === level);
}

function durationOf(record: Record<string, unknown>): number | undefined {
  const ms = record.duration_ms;
  if (typeof ms === "number" && Number.isFinite(ms) && ms >= 0) return ms;
  // slog writes a time.Duration as integer nanoseconds.
  const ns = record.duration;
  if (typeof ns === "number" && Number.isFinite(ns) && ns >= 0) return ns / 1_000_000;
  return undefined;
}

/** Parses one line into the viewer's columns; a line that is not a JSON object stays text. */
export function parseLine(raw: string, index: number): LogRecord {
  const haystack = raw.toLowerCase();
  let value: unknown;
  try {
    value = JSON.parse(raw);
  } catch {
    value = undefined;
  }
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    return { index, raw, parsed: false, message: raw, extra: {}, haystack };
  }
  const record = value as Record<string, unknown>;
  const extra: Record<string, unknown> = {};
  for (const [key, field] of Object.entries(record)) {
    if (!COLUMN_KEYS.has(key)) extra[key] = field;
  }
  const time =
    typeof record.time === "string" && !Number.isNaN(Date.parse(record.time))
      ? record.time
      : undefined;
  // A column value of an unexpected type is not dropped: it stays among the other fields.
  for (const key of ["time", "msg", "method", "path"] as const) {
    if (key in record && typeof record[key] !== "string") extra[key] = record[key];
  }
  if (time === undefined && typeof record.time === "string") extra.time = record.time;
  if ("status" in record && typeof record.status !== "number") extra.status = record.status;
  const durationMs = durationOf(record);
  if (durationMs === undefined) {
    if ("duration_ms" in record) extra.duration_ms = record.duration_ms;
    if ("duration" in record) extra.duration = record.duration;
  }
  if ("level" in record && levelOf(record.level) === undefined) extra.level = record.level;
  const parsed: LogRecord = {
    index,
    raw,
    parsed: true,
    message: typeof record.msg === "string" ? record.msg : "",
    extra,
    haystack,
  };
  const level = levelOf(record.level);
  if (level !== undefined) parsed.level = level;
  if (time !== undefined) parsed.time = time;
  if (typeof record.method === "string") parsed.method = record.method;
  if (typeof record.path === "string") parsed.path = record.path;
  if (typeof record.status === "number" && Number.isFinite(record.status)) {
    parsed.status = record.status;
  }
  if (durationMs !== undefined) parsed.durationMs = durationMs;
  return parsed;
}

/** The level segment of the viewer: every line or exactly one level. */
export type LevelFilter = "all" | LogLevel;

/** How many loaded lines each segment holds (lines without a level count only under "all"). */
export function levelCounts(records: readonly LogRecord[]): Record<LevelFilter, number> {
  const counts: Record<LevelFilter, number> = { all: 0, debug: 0, info: 0, warn: 0, error: 0 };
  for (const record of records) {
    counts.all += 1;
    if (record.level !== undefined) counts[record.level] += 1;
  }
  return counts;
}

/** The loaded lines that match the level segment and the text (case-insensitive, over the whole line). */
export function filterRecords(
  records: readonly LogRecord[],
  level: LevelFilter,
  text: string,
): LogRecord[] {
  const needle = text.trim().toLowerCase();
  return records.filter(
    (record) =>
      (level === "all" || record.level === level) &&
      (needle === "" || record.haystack.includes(needle)),
  );
}

/** The tone of an HTTP status: server errors bad, client errors a warning, the rest quiet. */
export function statusTone(status: number): "bad" | "warn" | "neutral" {
  if (status >= 500) return "bad";
  if (status >= 400) return "warn";
  return "neutral";
}

/** The other fields of a record as indented JSON (bidi controls made visible), or "" if none. */
export function extraJson(record: LogRecord): string {
  if (Object.keys(record.extra).length === 0) return "";
  return displayLine(JSON.stringify(record.extra, null, 2));
}

/**
 * The top of row `index` in a list of fixed-height rows where at most one row
 * (`expanded`) is taller by `extra` px (its details).
 */
export function rowTop(index: number, rowHeight: number, expanded?: number, extra = 0): number {
  return index * rowHeight + (expanded !== undefined && index > expanded ? extra : 0);
}

/** The row at offset `y` of such a list (unclamped). */
export function rowAt(y: number, rowHeight: number, expanded?: number, extra = 0): number {
  if (rowHeight <= 0) return 0;
  const offset = Math.max(0, y);
  if (expanded === undefined || offset < (expanded + 1) * rowHeight) {
    return Math.floor(offset / rowHeight);
  }
  if (offset < (expanded + 1) * rowHeight + extra) return expanded;
  return Math.floor((offset - extra) / rowHeight);
}

/** The rows to render of such a list: the rows in the viewport plus `overscan` on each side. */
export function windowRange(
  scrollTop: number,
  viewportHeight: number,
  rowHeight: number,
  count: number,
  expanded?: number,
  extra = 0,
  overscan = 10,
): { start: number; end: number } {
  if (count <= 0 || rowHeight <= 0) return { start: 0, end: 0 };
  const first = rowAt(scrollTop, rowHeight, expanded, extra);
  const last = rowAt(scrollTop + Math.max(0, viewportHeight), rowHeight, expanded, extra);
  const start = Math.max(0, Math.min(count, first - overscan));
  const end = Math.min(count, last + 1 + overscan);
  return { start, end: Math.max(start, end) };
}
