// Reading text back out of the xterm buffer: the cells of one row (for find
// and links, which map text positions to cells) and the visible output as
// plain text (TASK-0586, copy all and download). xterm keeps no escape
// sequences in its buffer, so what comes out here is already plain text.
import type { IBufferCell, IBufferLine, Terminal } from "@xterm/xterm";
import type { CellText } from "@/features/console/console-log";

/** Characters that take exactly one cell and one code unit (ASCII and Latin). */
const ONE_CELL_TEXT = /^[ -~ -˿]*$/;

/**
 * The cells of one buffer row. Rows whose text has one code unit per cell
 * take the fast path; others (wide characters, surrogate pairs, combining
 * marks) are read cell by cell.
 */
export function rowCells(line: IBufferLine, cols: number, cell: IBufferCell): CellText[] {
  const text = line.translateToString(false);
  if (text.length === cols && ONE_CELL_TEXT.test(text)) {
    return text.split("").map((chars) => ({ chars, width: 1 }));
  }
  const cells: CellText[] = [];
  for (let col = 0; col < line.length; col += 1) {
    const current = line.getCell(col, cell);
    cells.push({ chars: current?.getChars() ?? "", width: current?.getWidth() ?? 1 });
  }
  return cells;
}

/** The first and the last row of the logical line (a row and the rows wrapped onto it) that holds `row`. */
export function logicalRows(terminal: Terminal, row: number): { first: number; last: number } {
  const buffer = terminal.buffer.active;
  let first = row;
  while (first > 0 && buffer.getLine(first)?.isWrapped === true) first -= 1;
  let last = row;
  while (buffer.getLine(last + 1)?.isWrapped === true) last += 1;
  return { first, last };
}

/**
 * Everything the terminal holds (scrollback and screen) as plain text: one
 * line per logical line, wrapped rows joined again, trailing blanks of each
 * line and the empty rows below the output dropped. Ends with a newline
 * unless it is empty.
 */
export function bufferPlainText(terminal: Terminal): string {
  const buffer = terminal.buffer.active;
  const lines: string[] = [];
  let current = "";
  for (let row = 0; row < buffer.length; row += 1) {
    const line = buffer.getLine(row);
    if (line === undefined) continue;
    const continues = buffer.getLine(row + 1)?.isWrapped === true;
    // A row that wraps on keeps its trailing blanks: they are part of the line.
    current += line.translateToString(!continues);
    if (!continues) {
      lines.push(current);
      current = "";
    }
  }
  if (current !== "") lines.push(current);
  while (lines.length > 0 && lines.at(-1) === "") lines.pop();
  return lines.length === 0 ? "" : `${lines.join("\n")}\n`;
}
