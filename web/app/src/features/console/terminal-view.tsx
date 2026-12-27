import { useLingui } from "@lingui/react/macro";
import "@xterm/xterm/css/xterm.css";
import "@/features/console/terminal.css";
import "@/features/console/terminal-colors.css";
import { FitAddon } from "@xterm/addon-fit";
import { Terminal } from "@xterm/xterm";
import {
  type CSSProperties,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
  useEffect,
  useRef,
  useState,
} from "react";
import {
  CONSOLE_FONT_STACKS,
  type ConsoleFontFamily,
  useConsoleSettings,
} from "@/features/account/applied-preferences";
import { downgradeTrueColor } from "@/features/console/ansi";
import { loadConsoleFont } from "@/features/console/console-fonts";
import { loadOwnFace, type OwnFace, useOwnFont } from "@/features/console/own-font";
import { TERMINAL_THEME } from "@/features/console/palette";

/** Where console output goes. Only terminal data is written; nothing becomes HTML. */
export interface TerminalSink {
  writeLines(lines: readonly string[]): void;
  /** Clears the screen and the scrollback (before a new connection's backlog). */
  reset(): void;
}

/** What the rows use: a font of the list, or the account's own one. */
type ShownFont = ConsoleFontFamily | "own";

interface TerminalHandle {
  terminal: Terminal;
  refit: () => void;
  shown: ShownFont;
  /** The own font on the page, with the file it was made from. */
  own: { file: ArrayBuffer; face: OwnFace } | undefined;
  /** A file the browser could not read as a font. */
  unreadable: ArrayBuffer | undefined;
  /** The own font did not come in time, so the one of the list is shown. */
  late: boolean;
}

/** How long the terminal waits for the own font before it shows the one of the list. */
export const OWN_FONT_WAIT_MS = 1_000;

/** Switches `handle` to a font whose files are loaded; the own one comes with its `face`. */
function showFont(
  handle: TerminalHandle,
  section: HTMLElement | null,
  font: ConsoleFontFamily | { file: ArrayBuffer; face: OwnFace; instead: ConsoleFontFamily },
  onShown: (font: ShownFont) => void,
): void {
  const before = handle.own;
  const name = typeof font === "string" ? font : "own";
  const stack =
    typeof font === "string"
      ? CONSOLE_FONT_STACKS[font]
      : `"${font.face.family}", ${CONSOLE_FONT_STACKS[font.instead]}`;
  handle.shown = name;
  handle.own = typeof font === "string" ? undefined : { file: font.file, face: font.face };
  if (name === "own") handle.late = false;
  // The CSS stack first, then xterm re-measures with the same font (no frame
  // where the rows use the old stack with the new cell metrics).
  // The attribute is set at once; React commits the same value with `onShown`.
  if (section !== null) {
    section.style.setProperty("--halvo-terminal-own-font", stack);
    section.dataset.consoleFont = name;
  }
  onShown(name);
  handle.terminal.options.fontFamily = stack;
  handle.refit();
  before?.face.release();
}

/**
 * A read-only xterm.js 6 terminal with the fit addon (05 §1). Input goes through
 * the separate command field, never through the terminal (`disableStdin`).
 * `screenReaderMode` adds xterm's accessibility tree (rows as a list plus a
 * live region); without it every output row is aria-hidden.
 *
 * Font family, font size and scrollback follow the account preferences
 * (SPEC-0009 D25): a change is applied to the open terminal through its
 * options, so the console connection and the output stay. A family is applied
 * once its files are loaded, so xterm measures its cells with it. The account's
 * own font (TASK-0590) goes before the one of the list; that one is shown when
 * the file cannot be read or is slow. A slow file that comes later does not
 * change the rows while the person reads.
 */
export function TerminalView({
  label,
  onReady,
  reading,
  children,
}: {
  label: string;
  /**
   * Called with the sink and the terminal once it is open, and with undefined
   * when it closes; a returned function runs before the terminal is disposed.
   */
  onReady: (sink: TerminalSink | undefined, terminal: Terminal | undefined) => unknown;
  /** The person reads older lines or selects text: a late font waits. */
  reading?: boolean;
  /** Overlays inside the output region (the console's "new lines" button). */
  children?: ReactNode;
}) {
  const { t } = useLingui();
  const containerRef = useRef<HTMLDivElement>(null);
  const sectionRef = useRef<HTMLElement>(null);
  const handleRef = useRef<TerminalHandle | null>(null);
  const settings = useConsoleSettings();
  const { fontFamily, fontSize, scrollback } = settings;
  const own = useOwnFont(settings.ownFont);
  const ownPending = own.state === "pending";
  const ownFile = own.state === "ready" ? own.file : undefined;
  const busy = reading === true;
  const latest = useRef(settings);
  // The font the terminal and terminal.css use; it changes once the font is loaded.
  const [shownFont, setShownFont] = useState<ShownFont>("system");
  // Counts the terminals this view opened: each one starts with the system font.
  const [opened, setOpened] = useState(0);

  useEffect(() => {
    latest.current = settings;
  });

  // xterm speaks English by itself; it reads these when it announces something.
  const promptLabel = t`Console output`;
  const tooMuchOutput = t`Too much new output to read aloud. Go through the lines yourself.`;
  useEffect(() => {
    Terminal.strings.promptLabel = promptLabel;
    Terminal.strings.tooMuchOutput = tooMuchOutput;
  }, [promptLabel, tooMuchOutput]);

  useEffect(() => {
    const container = containerRef.current;
    if (container === null) return;
    const terminal = new Terminal({
      disableStdin: true,
      screenReaderMode: true,
      convertEol: true,
      cursorInactiveStyle: "none",
      cursorStyle: "bar",
      scrollback: latest.current.scrollback,
      fontFamily: CONSOLE_FONT_STACKS.system,
      fontSize: latest.current.fontSize,
      // Colours must match terminal-colors.css; the runtime <style> is blocked by the CSP.
      theme: TERMINAL_THEME,
    });
    if (terminal.options.disableStdin) {
      // Read-only output must let the browser move focus to and from the
      // separate command input, including backwards navigation with Shift+Tab.
      terminal.attachCustomKeyEventHandler(
        (event) =>
          event.key !== "Tab" &&
          !((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === "f"),
      );
    }
    // SPEC-0013 D35, T-E02: no link with a hidden target. OSC 8 gives a text any
    // address, xterm makes it a link by itself, and the host rule of
    // console-links.ts never sees it. Handled here, only the text is left.
    terminal.parser.registerOscHandler(8, () => true);
    const fit = new FitAddon();
    terminal.loadAddon(fit);
    terminal.open(container);
    // TASK-0433 (AC-05): input goes through the command field, so xterm's
    // hidden helper textarea is no tab stop (it swallowed typed text unseen).
    // The output region keeps its label and the screen-reader row list.
    terminal.textarea?.setAttribute("tabindex", "-1");
    const refit = () => {
      try {
        fit.fit();
      } catch {
        // Not measurable while hidden; the next resize fits again.
      }
    };
    refit();
    const handle: TerminalHandle = {
      terminal,
      refit,
      shown: "system",
      own: undefined,
      unreadable: undefined,
      late: false,
    };
    handleRef.current = handle;
    setOpened((count) => count + 1);
    const observer = typeof ResizeObserver === "function" ? new ResizeObserver(refit) : undefined;
    observer?.observe(container);
    const cleanup = onReady(
      {
        writeLines(lines) {
          for (const line of lines) terminal.writeln(downgradeTrueColor(line));
        },
        reset() {
          terminal.reset();
        },
      },
      terminal,
    );
    return () => {
      if (typeof cleanup === "function") (cleanup as () => void)();
      onReady(undefined, undefined);
      observer?.disconnect();
      handleRef.current = null;
      setShownFont("system");
      terminal.dispose();
      handle.own?.face.release();
    };
  }, [onReady]);

  useEffect(() => {
    const handle = handleRef.current;
    if (handle === null) return;
    handle.terminal.options.scrollback = scrollback;
    if (handle.terminal.options.fontSize !== fontSize) {
      handle.terminal.options.fontSize = fontSize;
      handle.refit();
    }
  }, [fontSize, scrollback]);

  useEffect(() => {
    const handle = handleRef.current;
    if (opened === 0 || handle === null) return;
    // A font load that ends after the next choice, or after the terminal, is void.
    let current = true;
    const showListed = async () => {
      if (handle.shown === fontFamily) return;
      await loadConsoleFont(fontFamily);
      if (current) showFont(handle, sectionRef.current, fontFamily, setShownFont);
    };
    const showOwn = async (file: ArrayBuffer) => {
      try {
        const face = await loadOwnFace(file);
        if (!current) face.release();
        else {
          const font = { file, face, instead: fontFamily };
          showFont(handle, sectionRef.current, font, setShownFont);
        }
      } catch {
        if (!current) return;
        handle.unreadable = file;
        await showListed();
      }
    };
    let timer: ReturnType<typeof setTimeout> | undefined;
    if (ownPending && !handle.late) {
      timer = setTimeout(() => {
        handle.late = true;
        void showListed();
      }, OWN_FONT_WAIT_MS);
    } else if (ownFile === undefined || ownFile === handle.unreadable) {
      handle.late = ownPending;
      void showListed();
    } else if (ownFile !== handle.own?.file && !(handle.late && busy)) {
      void showOwn(ownFile);
    }
    return () => {
      current = false;
      clearTimeout(timer);
    };
  }, [opened, fontFamily, ownPending, ownFile, busy]);

  return (
    // TASK-0480 (SPEC-0001 AC-47, WCAG 2.1.1): the output region itself is the
    // console's tab stop, so a keyboard user can reach the output and scroll it
    // (arrows, Page Up/Down, Home/End); xterm's helper textarea stays out of the
    // tab order (TASK-0433 AC-05).
    <section
      ref={sectionRef}
      aria-label={label}
      // biome-ignore lint/a11y/noNoninteractiveTabindex: a scrollable region must be reachable by keyboard (WCAG 2.1.1, axe scrollable-region-focusable).
      tabIndex={0}
      onKeyDown={(event) => scrollByKey(event, handleRef.current?.terminal)}
      data-console-font={shownFont}
      // A custom property set through the CSSOM (not an inline style attribute),
      // so the strict CSP allows it; terminal.css sizes the rows with it.
      style={{ "--halvo-terminal-font-size": `${fontSize}px` } as CSSProperties}
      // TASK-0322: the console box sets the height; the output takes what the
      // header, notices and the command field leave.
      className="halvo-terminal relative min-h-24 min-w-0 flex-1 overflow-hidden rounded-t-lg px-2.5 py-2 sm:px-4 sm:py-3 outline-none focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring focus-visible:outline-solid"
    >
      <div ref={containerRef} className="size-full" />
      {children}
    </section>
  );
}

/** Scrolls the read-only output with the keys a focused scroll region answers to. */
function scrollByKey(event: ReactKeyboardEvent<HTMLElement>, terminal: Terminal | undefined) {
  // Only the region itself: overlays inside it (the "new lines" button) keep their keys.
  if (terminal === undefined || event.target !== event.currentTarget) return;
  if (event.altKey || event.ctrlKey || event.metaKey) return;
  switch (event.key) {
    case "ArrowUp":
      terminal.scrollLines(-1);
      break;
    case "ArrowDown":
      terminal.scrollLines(1);
      break;
    case "PageUp":
      terminal.scrollPages(-1);
      break;
    case "PageDown":
      terminal.scrollPages(1);
      break;
    case "Home":
      terminal.scrollToTop();
      break;
    case "End":
      terminal.scrollToBottom();
      break;
    default:
      return;
  }
  event.preventDefault();
}
