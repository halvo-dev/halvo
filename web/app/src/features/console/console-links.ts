// TASK-0586 (AC-03): clickable web addresses in the console output, through
// xterm's own link provider API (no addon). Only http(s) addresses become
// links; `javascript:`, `data:`, `file:` and every other scheme stay text.
// A link opens in a new tab without an opener or a referrer.
import type { ILink, ILinkProvider, Terminal } from "@xterm/xterm";
import { logicalLine } from "@/features/console/console-log";
import { logicalRows, rowCells } from "@/features/console/terminal-buffer";

/** A web address in plain text: where it starts (code units), its text and the normalised URL. */
export interface FoundLink {
  index: number;
  text: string;
  href: string;
}

// Starts with the scheme; ends at whitespace, quotes or angle brackets.
const CANDIDATE = /\bhttps?:\/\/[^\s"'`<>]+/giu;
// Sentence punctuation right after an address is not part of it.
const TRAILING = /[.,;:!?]+$/u;

/**
 * Never a link, for no viewer (SPEC-0013 D35, T-E02): a tenant's output must
 * not lead someone else to the Hytale page that authorises the tenant's code.
 * The owner gets there through the sign-in dialog of the egg feature.
 */
const UNLINKED_HOST = "oauth.accounts.hytale.com";

/**
 * The normalised address when `text` is an http(s) URL that may be a link,
 * else undefined. The host is compared after parsing, so case, a port, user
 * info, percent-encoding or a trailing dot do not hide it.
 */
export function webHref(text: string): string | undefined {
  let url: URL;
  try {
    url = new URL(text);
  } catch {
    return undefined;
  }
  if (url.hostname.replace(/\.+$/u, "") === UNLINKED_HOST) return undefined;
  return url.protocol === "http:" || url.protocol === "https:" ? url.href : undefined;
}

/** Drops closing brackets that have no opening one inside the address ("(see https://x.example)"). */
function trimUnbalanced(text: string): string {
  let value = text;
  for (;;) {
    const stripped = value.replace(TRAILING, "");
    const last = stripped.at(-1);
    const open = last === ")" ? "(" : last === "]" ? "[" : undefined;
    if (open === undefined || last === undefined) return stripped;
    const opened = stripped.split(open).length - 1;
    const closed = stripped.split(last).length - 1;
    if (closed <= opened) return stripped;
    value = stripped.slice(0, -1);
  }
}

/** Every http(s) address in `text` that may be a link, in order. */
export function findWebLinks(text: string): FoundLink[] {
  const found: FoundLink[] = [];
  for (const match of text.matchAll(CANDIDATE)) {
    const candidate = trimUnbalanced(match[0]);
    const href = webHref(candidate);
    if (href === undefined) continue;
    found.push({ index: match.index, text: candidate, href });
  }
  return found;
}

/**
 * Opens `href` in a new tab with `rel="noopener noreferrer"`: the console
 * page is neither reachable from the new page nor named as its referrer.
 * What {@link webHref} refuses is refused here as well.
 */
export function openWebLink(href: string): void {
  const checked = webHref(href);
  if (checked === undefined) return;
  const link = document.createElement("a");
  link.href = checked;
  link.target = "_blank";
  link.rel = "noopener noreferrer";
  link.hidden = true;
  document.body.append(link);
  link.click();
  link.remove();
}

/**
 * The console's link provider: the web addresses of the logical line that
 * holds the asked row (an address may wrap onto the next rows), with their
 * cell ranges (1-based, the end inclusive).
 */
export function webLinkProvider(
  terminal: Terminal,
  open: (href: string) => void = openWebLink,
): ILinkProvider {
  return {
    provideLinks(bufferLineNumber, callback) {
      const buffer = terminal.buffer.active;
      const row = bufferLineNumber - 1;
      if (buffer.getLine(row) === undefined) {
        callback(undefined);
        return;
      }
      const { first, last } = logicalRows(terminal, row);
      const cell = buffer.getNullCell();
      const rows = [];
      for (let index = first; index <= last; index += 1) {
        const line = buffer.getLine(index);
        if (line !== undefined) rows.push(rowCells(line, terminal.cols, cell));
      }
      const line = logicalLine(rows, first);
      const links: ILink[] = [];
      for (const found of findWebLinks(line.text)) {
        const start = line.cells[found.index];
        const end = line.cells[found.index + found.text.length - 1];
        if (start === undefined || end === undefined) continue;
        if (row < start.row || row > end.row) continue;
        links.push({
          range: {
            start: { x: start.col + 1, y: start.row + 1 },
            end: { x: end.col + end.width, y: end.row + 1 },
          },
          text: found.text,
          decorations: { pointerCursor: true, underline: true },
          activate: () => open(found.href),
        });
      }
      callback(links.length > 0 ? links : undefined);
    },
  };
}
