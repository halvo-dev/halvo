// TASK-0433 (AC-02, AC-03): what the console shows of its output. It sits
// between the socket's terminal stream and the xterm view: it keeps the
// recent lines (raw and as plain text), writes only the lines of the level
// filter, holds new lines while the person paused "Follow" (and counts them),
// finds text in the terminal buffer and selects the current match.
// TASK-0586: a carriage return overwrites its line before anything is kept or
// written (AC-04); web addresses are links (AC-03); the shown output can be
// read back as plain text for "Copy all" and "Download" (AC-01); a password
// prompt as the newest line marks the command field secret.
import type { Terminal } from "@xterm/xterm";
import { useCallback, useMemo, useRef, useState } from "react";
import { isPasswordPrompt } from "@/features/console/console-history";
import { webLinkProvider } from "@/features/console/console-links";
import {
  type CellText,
  type ConsoleFilter,
  collapseCarriageReturns,
  type FindMatch,
  findInLine,
  lastErrorLine,
  logicalLine,
  matchesFilter,
  plainText,
} from "@/features/console/console-log";
import { bufferPlainText, rowCells } from "@/features/console/terminal-buffer";
import type { TerminalSink } from "@/features/console/terminal-view";

/** Lines kept for the filter and the crash summary (the daemon's backlog is ≤ 500). */
export const MAX_KEPT_LINES = 10_000;

/** A followed output counts as settled after so many frames in a row at its end. */
const SETTLED_FRAMES = 6;
/** About two seconds: an output that does not settle must not keep the page busy. */
const HOLD_FRAMES_MAX = 120;
/** What a reader moves the output with. */
const READER_EVENTS = ["wheel", "pointerdown", "touchstart", "keydown"] as const;

interface Line {
  raw: string;
  plain: string;
}

export interface FindState {
  query: string;
  /** Number of matches in the terminal buffer. */
  total: number;
  /** 0-based index of the selected match; -1 without matches. */
  current: number;
}

const NO_FIND: FindState = { query: "", total: 0, current: -1 };

/**
 * `attachStream` is the console's `attachTerminal`: it receives the filtered
 * sink. Pass `onTerminal` to `TerminalView`.
 */
export function useConsoleView(attachStream: (sink: TerminalSink | undefined) => void) {
  const [filter, setFilterState] = useState<ConsoleFilter>("all");
  // `paused`: the person turned "Follow" off; new lines are held, not written.
  const [paused, setPaused] = useState(false);
  // The viewport is scrolled up (by the person or to a find match).
  const [scrolledUp, setScrolledUp] = useState(false);
  const [newLines, setNewLines] = useState(0);
  const [find, setFind] = useState<FindState>(NO_FIND);
  // The selected output, for the toolbar's copy button (shown only with a selection).
  const [selectionText, setSelectionText] = useState("");
  const [match, setMatch] = useState<FindMatch | undefined>(undefined);
  const [viewportY, setViewportY] = useState(0);
  // Bumped when xterm resizes (a notice above it appears): the mark is placed again.
  const [layout, setLayout] = useState(0);
  // Whether any output was kept since the last reset ("Copy all", "Download").
  const [hasOutput, setHasOutput] = useState(false);
  // The newest output line is a password prompt (console-history.ts).
  const [passwordPrompt, setPasswordPrompt] = useState(false);
  // The level filter hides every line of the output.
  const [nothingShown, setNothingShown] = useState(false);

  const terminalRef = useRef<Terminal | undefined>(undefined);
  const viewSinkRef = useRef<TerminalSink | undefined>(undefined);
  const linesRef = useRef<Line[]>([]);
  const heldRef = useRef<string[]>([]);
  // More lines arrived while paused than are kept: resume redraws.
  const heldOverflowRef = useRef(false);
  const filterRef = useRef<ConsoleFilter>("all");
  const pausedRef = useRef(false);
  // Whether a line passed the filter since the last reset or redraw.
  const shownRef = useRef(false);
  const topRef = useRef<number | undefined>(undefined);
  const matchesRef = useRef<FindMatch[]>([]);
  const findRef = useRef<FindState>(NO_FIND);
  const refindQueued = useRef(false);
  // The output was followed when its size changed: it is led back to the end.
  const holdingEndRef = useRef(false);
  // Only a reader, or a match that is shown, leaves the end of a followed output.
  const mayLeaveEndRef = useRef(false);
  // Drops a restore of the reading position, or of the end, that waits for its frame.
  const cancelRestoreRef = useRef<() => void>(() => undefined);

  const atBottom = useCallback((): boolean => {
    const terminal = terminalRef.current;
    if (terminal === undefined) return true;
    const buffer = terminal.buffer.active;
    return buffer.viewportY >= buffer.baseY;
  }, []);

  /** Scrolls to the end once xterm has parsed every pending write (writes are async). */
  const scrollToEnd = useCallback(() => {
    const terminal = terminalRef.current;
    terminal?.write("", () => showEnd(terminal));
  }, []);

  // The current find match (or revealed line). It is drawn by the console as
  // its own overlay: xterm's selection writes `style` attributes into the
  // selected cells, which the CSP blocks (and reports).
  const select = useCallback((match: FindMatch | undefined) => {
    const terminal = terminalRef.current;
    setMatch(match);
    if (terminal === undefined || match === undefined) return;
    cancelRestoreRef.current();
    mayLeaveEndRef.current = true;
    terminal.scrollToLine(Math.max(0, match.row - Math.floor(terminal.rows / 2)));
    setViewportY(terminal.buffer.active.viewportY);
  }, []);

  /**
   * Recomputes the matches of the current query; keeps the selected index
   * where it can and moves the drawn match with it, or clears it when there
   * is none (review should-fix 1). Only "last" scrolls.
   */
  const refind = useCallback(
    (moveTo?: "last" | "keep") => {
      const terminal = terminalRef.current;
      const state = findRef.current;
      if (terminal === undefined || state.query === "") {
        matchesRef.current = [];
        return;
      }
      const matches = bufferMatches(terminal, state.query);
      matchesRef.current = matches;
      const current =
        matches.length === 0
          ? -1
          : moveTo === "last"
            ? matches.length - 1
            : Math.min(Math.max(0, state.current), matches.length - 1);
      const next = { query: state.query, total: matches.length, current };
      findRef.current = next;
      setFind(next);
      if (moveTo === "last") select(matches[current]);
      else setMatch(matches[current]);
    },
    [select],
  );

  const queueRefind = useCallback(() => {
    if (findRef.current.query === "" || refindQueued.current) return;
    const terminal = terminalRef.current;
    if (terminal === undefined) return;
    refindQueued.current = true;
    // After xterm has parsed the pending writes, so the matches see the new rows.
    terminal.write("", () => {
      refindQueued.current = false;
      refind("keep");
    });
  }, [refind]);

  const writeVisible = useCallback(
    (lines: readonly string[]) => {
      const sink = viewSinkRef.current;
      if (sink === undefined || lines.length === 0) return;
      const following = !pausedRef.current && (holdingEndRef.current || atBottom());
      sink.writeLines(lines);
      if (following) scrollToEnd();
      else setNewLines((count) => count + lines.length);
      queueRefind();
    },
    [atBottom, queueRefind, scrollToEnd],
  );

  /** Clears the terminal and writes every kept line of the filter again. */
  const redraw = useCallback(() => {
    const sink = viewSinkRef.current;
    if (sink === undefined) return;
    cancelRestoreRef.current();
    heldRef.current = [];
    heldOverflowRef.current = false;
    sink.reset();
    const visible = linesRef.current
      .filter((line) => matchesFilter(line.plain, filterRef.current))
      .map((line) => line.raw);
    if (visible.length > 0) sink.writeLines(visible);
    shownRef.current = visible.length > 0;
    setNothingShown(visible.length === 0 && linesRef.current.length > 0);
    scrollToEnd();
    setNewLines(0);
    setScrolledUp(false);
    queueRefind();
  }, [queueRefind, scrollToEnd]);

  const streamSink = useMemo<TerminalSink>(
    () => ({
      writeLines(lines) {
        const kept = linesRef.current;
        const visible: string[] = [];
        let newest: string | undefined;
        for (const line of lines) {
          const raw = collapseCarriageReturns(line);
          const plain = plainText(raw);
          kept.push({ raw, plain });
          newest = plain;
          if (matchesFilter(plain, filterRef.current)) visible.push(raw);
        }
        if (kept.length > MAX_KEPT_LINES) kept.splice(0, kept.length - MAX_KEPT_LINES);
        if (newest !== undefined) {
          setHasOutput(true);
          setPasswordPrompt(isPasswordPrompt(newest));
        }
        if (visible.length === 0) {
          if (newest !== undefined && !shownRef.current) setNothingShown(true);
          return;
        }
        shownRef.current = true;
        setNothingShown(false);
        if (pausedRef.current) {
          // Bounded like the kept lines (review should-fix 3): past the
          // limit, resuming redraws from the kept lines instead.
          const held = heldRef.current;
          held.push(...visible);
          if (held.length > MAX_KEPT_LINES) {
            held.splice(0, held.length - MAX_KEPT_LINES);
            heldOverflowRef.current = true;
          }
          setNewLines((count) => count + visible.length);
          return;
        }
        writeVisible(visible);
      },
      reset() {
        linesRef.current = [];
        heldRef.current = [];
        heldOverflowRef.current = false;
        // `nothingShown` stays until the new backlog arrives, so a reconnect
        // does not announce the same empty result again.
        shownRef.current = false;
        viewSinkRef.current?.reset();
        setNewLines(0);
        setHasOutput(false);
        setPasswordPrompt(false);
        queueRefind();
      },
    }),
    [writeVisible, queueRefind],
  );

  const onTerminal = useCallback(
    (sink: TerminalSink | undefined, terminal: Terminal | undefined) => {
      viewSinkRef.current = sink;
      if (sink === undefined || terminal === undefined) {
        terminalRef.current = undefined;
        attachStream(undefined);
        return () => undefined;
      }
      // A terminal without the scroll API (the unit tests' stand-in) still
      // gets the filtered stream; find, follow and selection need the real one.
      if (typeof terminal.onScroll !== "function") {
        terminalRef.current = undefined;
        attachStream(streamSink);
        return () => undefined;
      }
      terminalRef.current = terminal;
      mayLeaveEndRef.current = false;
      let cols = terminal.cols;
      let frame = 0;
      let restoring = false;
      // The reading position: the top row while the reader is paused or
      // scrolled up, undefined while the output is followed.
      const place = () => {
        if (restoring) return;
        const top = terminal.buffer.active.viewportY;
        const reading = pausedRef.current || !atBottom();
        // Back at the end: the next one to leave it is a reader again.
        if (!reading && topRef.current !== undefined) mayLeaveEndRef.current = false;
        topRef.current = reading ? top : undefined;
      };
      const update = () => {
        setViewportY(terminal.buffer.active.viewportY);
        // Off the end for a moment, but not by the reader.
        if (holdingEndRef.current) return;
        // The same, longer after another size than holdEnd looked.
        const followed = topRef.current === undefined && !pausedRef.current;
        if (followed && !restoring && !atBottom() && !mayLeaveEndRef.current) {
          holdEnd();
          return;
        }
        place();
        const bottom = atBottom();
        setScrolledUp(!bottom);
        if (bottom && !pausedRef.current) setNewLines(0);
      };
      const scroll = terminal.onScroll(update);
      const cancelRestore = () => {
        cancelAnimationFrame(frame);
        restoring = false;
        holdingEndRef.current = false;
      };
      cancelRestoreRef.current = cancelRestore;
      // TASK-0590: after another size (the window, the font) xterm brings its own
      // scroll position up to date some frames later, which can move the view
      // off the end although nobody scrolled. Lead it back until it stays there.
      const holdEnd = () => {
        cancelRestore();
        holdingEndRef.current = true;
        let settled = 0;
        let frames = 0;
        const look = () => {
          settled = atBottom() ? settled + 1 : 0;
          frames += 1;
          if (settled >= SETTLED_FRAMES || frames >= HOLD_FRAMES_MAX) {
            holdingEndRef.current = false;
            // It cannot be led back: show the button instead of trying for ever.
            if (settled === 0) mayLeaveEndRef.current = true;
            update();
            return;
          }
          if (settled === 0) showEnd(terminal);
          frame = requestAnimationFrame(look);
        };
        look();
      };
      const resize = terminal.onResize(() => {
        setLayout((value) => value + 1);
        // xterm keeps the last row in place when the height changes (a message
        // under the output appears); a reader's first row has to stay instead.
        // Another width wraps the rows anew, so the old row number means nothing.
        const top = topRef.current;
        const sameWidth = terminal.cols === cols;
        cols = terminal.cols;
        if (top === undefined && !pausedRef.current) {
          holdEnd();
          return;
        }
        if (top === undefined || !sameWidth) {
          update();
          return;
        }
        // xterm scrolls relative to a position it brings up to date in a later
        // frame, so the first try can land beside the row: look and try again.
        cancelRestore();
        restoring = true;
        let tries = 0;
        const restore = () => {
          terminal.scrollToLine(top);
          tries += 1;
          const { viewportY: at, baseY } = terminal.buffer.active;
          if (at !== Math.min(top, baseY) && tries < 6) {
            frame = requestAnimationFrame(restore);
            return;
          }
          restoring = false;
          update();
        };
        frame = requestAnimationFrame(restore);
      });
      const selection = terminal.onSelectionChange(() => setSelectionText(terminal.getSelection()));
      const links = terminal.registerLinkProvider(webLinkProvider(terminal));
      // A wheel or drag on the viewport moves it without a buffer scroll event.
      const element = terminal.element;
      const onViewport = () => requestAnimationFrame(update);
      element?.addEventListener("wheel", onViewport, { passive: true });
      element?.addEventListener("pointerup", onViewport);
      element?.addEventListener("keyup", onViewport);
      // The reader takes over at once; the region around the terminal has the keys.
      const region = element?.closest("section") ?? element;
      const onReader = () => {
        mayLeaveEndRef.current = true;
        if (holdingEndRef.current) cancelRestore();
      };
      for (const name of READER_EVENTS) {
        region?.addEventListener(name, onReader, { capture: true, passive: true });
      }
      attachStream(streamSink);
      return () => {
        cancelRestore();
        for (const name of READER_EVENTS) {
          region?.removeEventListener(name, onReader, { capture: true });
        }
        scroll.dispose();
        resize.dispose();
        selection.dispose();
        links.dispose();
        setSelectionText("");
        element?.removeEventListener("wheel", onViewport);
        element?.removeEventListener("pointerup", onViewport);
        element?.removeEventListener("keyup", onViewport);
      };
    },
    [attachStream, streamSink, atBottom],
  );

  const setFilter = useCallback(
    (next: ConsoleFilter) => {
      if (filterRef.current === next) return;
      filterRef.current = next;
      setFilterState(next);
      redraw();
    },
    [redraw],
  );

  /** Turns "Follow" on (writes the held lines, jumps to the end) or off (holds new lines). */
  const setFollow = useCallback(
    (on: boolean) => {
      if (!on) {
        cancelRestoreRef.current();
        pausedRef.current = true;
        topRef.current = terminalRef.current?.buffer.active.viewportY;
        setPaused(true);
        return;
      }
      pausedRef.current = false;
      // Following again wins over a place a height change was about to restore.
      cancelRestoreRef.current();
      topRef.current = undefined;
      mayLeaveEndRef.current = false;
      setPaused(false);
      if (heldOverflowRef.current) {
        redraw();
        return;
      }
      const held = heldRef.current;
      heldRef.current = [];
      if (held.length > 0) viewSinkRef.current?.writeLines(held);
      setMatch(undefined);
      scrollToEnd();
      setNewLines(0);
      setScrolledUp(false);
      queueRefind();
    },
    [queueRefind, scrollToEnd, redraw],
  );

  const setQuery = useCallback(
    (query: string) => {
      findRef.current = { query, total: 0, current: -1 };
      if (query === "") {
        matchesRef.current = [];
        setFind(NO_FIND);
        setMatch(undefined);
        return;
      }
      refind("last");
      // Lines may still wait in xterm's write queue: search again once parsed.
      const terminal = terminalRef.current;
      terminal?.write("", () => {
        if (findRef.current.query === query) refind(findRef.current.total === 0 ? "last" : "keep");
      });
    },
    [refind],
  );

  /** Moves to the next (1) or previous (-1) match, wrapping around. */
  const step = useCallback(
    (direction: 1 | -1) => {
      refind("keep");
      const matches = matchesRef.current;
      if (matches.length === 0) return;
      const state = findRef.current;
      const current = (state.current + direction + matches.length) % matches.length;
      const next = { ...state, current };
      findRef.current = next;
      setFind(next);
      select(matches[current]);
    },
    [refind, select],
  );

  /** The newest error line of the kept output (else the newest line). */
  const lastError = useCallback(
    () => lastErrorLine(linesRef.current.slice(-500).map((line) => line.plain)),
    [],
  );

  /**
   * "Show in log" (review B3): shows every line and the newest output, then,
   * once xterm has parsed those writes, marks and scrolls to the newest line
   * that contains `text`.
   */
  const reveal = useCallback(
    (text: string) => {
      const terminal = terminalRef.current;
      if (terminal === undefined || text === "") return;
      if (filterRef.current !== "all") {
        filterRef.current = "all";
        setFilterState("all");
        redraw();
      }
      if (pausedRef.current) setFollow(true);
      terminal.write("", () => {
        const found = bufferMatches(terminal, text);
        select(found[found.length - 1]);
      });
    },
    [redraw, setFollow, select],
  );

  /**
   * The output as shown, as plain text (AC-01): the terminal's lines (only
   * those of the level filter, without held ones), escape sequences removed.
   */
  const shownText = useCallback((): string => {
    const terminal = terminalRef.current;
    if (terminal !== undefined) return bufferPlainText(terminal);
    // The unit tests' stand-in terminal has no buffer: the kept lines of the filter.
    const lines = linesRef.current
      .filter((line) => matchesFilter(line.plain, filterRef.current))
      .map((line) => line.plain);
    return lines.length === 0 ? "" : `${lines.join("\n")}\n`;
  }, []);

  return {
    onTerminal,
    hasOutput,
    shownText,
    passwordPrompt,
    filter,
    setFilter,
    nothingShown,
    following: !paused && !scrolledUp,
    setFollow,
    newLines,
    find,
    setQuery,
    findNext: () => step(1),
    findPrevious: () => step(-1),
    selectionText,
    lastError,
    reveal,
    /**
     * Where the current match is drawn, in px relative to `container` (the
     * output region); undefined when there is none or it is scrolled out.
     */
    matchBox: (container: HTMLElement | null) =>
      matchBox(terminalRef.current, match, viewportY, container),
    /** Changes whenever the mark may have to move (for the overlay's effect). */
    markKey: `${match?.row ?? -1}:${match?.col ?? -1}:${viewportY}:${layout}`,
  };
}

/**
 * Shows the end of the output. xterm scrolls relative to a position of its own;
 * after quick size changes that one can stand at the end while the rows do not,
 * and then `scrollToBottom` does nothing. One line back brings both together.
 */
function showEnd(terminal: Terminal): void {
  const buffer = terminal.buffer.active;
  terminal.scrollToBottom();
  if (buffer.viewportY >= buffer.baseY) return;
  terminal.scrollLines(-1);
  terminal.scrollToBottom();
}

export type ConsoleView = ReturnType<typeof useConsoleView>;

/**
 * Every match of `query` in the terminal buffer, one logical line (a row and
 * the rows wrapped onto it) at a time, mapped to cells (terminal-buffer.ts).
 */
function bufferMatches(terminal: Terminal, query: string): FindMatch[] {
  const buffer = terminal.buffer.active;
  const cols = terminal.cols;
  const matches: FindMatch[] = [];
  const cell = buffer.getNullCell();
  let start = 0;
  let rows: CellText[][] = [];
  const flush = () => {
    if (rows.length > 0) matches.push(...findInLine(logicalLine(rows, start), query, cols));
  };
  for (let row = 0; row < buffer.length; row += 1) {
    const line = buffer.getLine(row);
    if (line === undefined) continue;
    if (!line.isWrapped) {
      flush();
      start = row;
      rows = [];
    }
    rows.push(rowCells(line, cols, cell));
  }
  flush();
  return matches;
}

export interface MatchBox {
  left: number;
  top: number;
  width: number;
  height: number;
}

function matchBox(
  terminal: Terminal | undefined,
  match: FindMatch | undefined,
  viewportY: number,
  container: HTMLElement | null,
): MatchBox | undefined {
  if (terminal === undefined || match === undefined || container === null) return undefined;
  const line = match.row - viewportY;
  if (line < 0 || line >= terminal.rows) return undefined;
  const screen = terminal.element?.querySelector(".xterm-screen");
  if (!(screen instanceof HTMLElement) || terminal.cols <= 0 || terminal.rows <= 0) {
    return undefined;
  }
  const area = screen.getBoundingClientRect();
  const origin = container.getBoundingClientRect();
  const cellWidth = area.width / terminal.cols;
  const cellHeight = area.height / terminal.rows;
  // A match that wraps is marked on its first row.
  const cells = Math.min(match.length, terminal.cols - match.col);
  return {
    left: area.left - origin.left + match.col * cellWidth,
    top: area.top - origin.top + line * cellHeight,
    width: cells * cellWidth,
    height: cellHeight,
  };
}
