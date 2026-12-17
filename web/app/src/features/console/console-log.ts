// TASK-0433 (AC-02, AC-03): the console's level filter, find and the last
// error line work on the plain text of the lines the daemon sent. ANSI escape
// sequences are removed first; nothing here becomes HTML.

/** The level filter of the console toolbar. */
export type ConsoleFilter = "all" | "warnings" | "errors";

export type LineLevel = "info" | "warning" | "error";

const ESC = String.fromCharCode(27);
const BEL = String.fromCharCode(7);
// CSI (colours, cursor) and OSC (titles, links) sequences, and single-char escapes.
const ANSI = new RegExp(
  `${ESC}(?:\\[[0-?]*[ -/]*[@-~]|\\][^${BEL}${ESC}]*(?:${BEL}|${ESC}\\\\)|[@-Z\\\\-_])`,
  "g",
);

/** The line without ANSI escape sequences. */
export function plainText(line: string): string {
  return line.replace(ANSI, "");
}

// Colour and text attributes (SGR): the only sequences an overwritten part passes on.
const SGR = new RegExp(`${ESC}\\[[0-9;:]*m`, "g");

/**
 * TASK-0586 (AC-04): a carriage return inside a line takes the cursor back to
 * its start, so what follows overwrites the line, as in a terminal. Progress
 * output ("10%\r20%\r30%") therefore shows only its newest state instead of
 * stacking (a long line wraps, and xterm's own `\r` returns only to the start
 * of the last row). The newest part replaces the whole line, so a shorter
 * one leaves no remains of the longer one before it ("Done", not
 * "Doneloading 100%"). Colours set in the overwritten parts still apply. A
 * trailing `\r` only moves the cursor and overwrites nothing. The daemon
 * splits lines at `\n` and strips a final `\r\n` (internal/daemon/console).
 */
export function collapseCarriageReturns(line: string): string {
  if (!line.includes("\r")) return line;
  const parts = line.split("\r");
  while (parts.length > 1 && parts.at(-1) === "") parts.pop();
  const newest = parts.pop() ?? "";
  const carried = parts.map((part) => (part.match(SGR) ?? []).join("")).join("");
  return carried + newest;
}

// Game servers log the level as an upper-case word ("[12:00:01 WARN]:",
// "[Server thread/ERROR]", "SEVERE", "FATAL"); a Java stack trace names an
// exception or starts its frames with "at ".
const ERROR = /\b(?:ERROR|SEVERE|FATAL|CRITICAL|CRIT|EMERG(?:ENCY)?)\b|Exception\b|^\s+at \S+\(/;
const WARNING = /\bWARN(?:ING)?\b|\bWarning:/;

/** The level of one plain line, read from the level word it contains. */
export function lineLevel(plain: string): LineLevel {
  if (ERROR.test(plain)) return "error";
  if (WARNING.test(plain)) return "warning";
  return "info";
}

/** Whether a plain line is shown under `filter`: warnings include errors. */
export function matchesFilter(plain: string, filter: ConsoleFilter): boolean {
  if (filter === "all") return true;
  const level = lineLevel(plain);
  return filter === "errors" ? level === "error" : level !== "info";
}

/** The newest error line, else the newest non-blank line; undefined when there is none. */
export function lastErrorLine(plainLines: readonly string[]): string | undefined {
  let fallback: string | undefined;
  for (let index = plainLines.length - 1; index >= 0; index -= 1) {
    const line = plainLines[index] ?? "";
    if (line.trim() === "") continue;
    if (lineLevel(line) === "error") return line.trim();
    fallback ??= line.trim();
  }
  return fallback;
}

/** A find match in the terminal buffer: the first cell and the length in cells on that row. */
export interface FindMatch {
  row: number;
  col: number;
  length: number;
}

/** What one terminal cell shows: its characters ("" when empty) and its width (0 = the right half of a wide character). */
export interface CellText {
  chars: string;
  width: number;
}

/**
 * One logical line (a buffer row and the rows wrapped onto it) as text, with
 * the cell of every UTF-16 code unit, so a match in the text maps back to
 * terminal cells: wide characters take two cells, a surrogate pair or a
 * combining sequence shares one (review should-fix 2).
 */
export interface LogicalLine {
  text: string;
  cells: { row: number; col: number; width: number }[];
}

export function logicalLine(rows: readonly (readonly CellText[])[], startRow: number): LogicalLine {
  let text = "";
  const cells: LogicalLine["cells"] = [];
  rows.forEach((row, offset) => {
    row.forEach((cell, col) => {
      if (cell.width === 0) return;
      const chars = cell.chars === "" ? " " : cell.chars;
      text += chars;
      for (let unit = 0; unit < chars.length; unit += 1) {
        cells.push({ row: startRow + offset, col, width: cell.width });
      }
    });
  });
  return { text, cells };
}

function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/**
 * Every case-insensitive occurrence of `query` in `line`, as cells. A match
 * that wraps is reported up to the end of its first row (`cols` cells wide).
 */
export function findInLine(line: LogicalLine, query: string, cols: number): FindMatch[] {
  if (query === "" || cols <= 0) return [];
  const matches: FindMatch[] = [];
  const pattern = new RegExp(escapeRegExp(query), "giu");
  for (const found of line.text.matchAll(pattern)) {
    const first = line.cells[found.index];
    const last = line.cells[found.index + found[0].length - 1];
    if (first === undefined || last === undefined || found[0].length === 0) continue;
    const length = last.row === first.row ? last.col + last.width - first.col : cols - first.col;
    matches.push({ row: first.row, col: first.col, length });
  }
  return matches;
}
