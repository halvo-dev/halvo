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
  type RefObject,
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
import { TERMINAL_THEME } from "@/features/console/palette";

/** Where console output goes. Only terminal data is written; nothing becomes HTML. */
export interface TerminalSink {
  writeLines(lines: readonly string[]): void;
  /** Clears the screen and the scrollback (before a new connection's backlog). */
  reset(): void;
}

interface TerminalHandle {
  terminal: Terminal;
  refit: () => void;
  /** The family last asked for; a later request supersedes a pending load. */
  requested: ConsoleFontFamily;
  disposed: boolean;
}

/** Switches `handle` to `family` once its files are loaded (at once for `system`). */
function applyFamily(
  handle: TerminalHandle,
  family: ConsoleFontFamily,
  section: RefObject<HTMLElement | null>,
  onApplied: (family: ConsoleFontFamily) => void,
): void {
  handle.requested = family;
  void loadConsoleFont(family).then(() => {
    if (handle.disposed || handle.requested !== family) return;
    // The CSS stack first, then xterm re-measures with the same font (no frame
    // where the rows use the old stack with the new cell metrics).
    // The attribute is set at once; React commits the same value with `onApplied`.
    if (section.current !== null) section.current.dataset.consoleFont = family;
    onApplied(family);
    handle.terminal.options.fontFamily = CONSOLE_FONT_STACKS[family];
    handle.refit();
  });
}

/**
 * A read-only xterm.js 6 terminal with the fit addon (05 §1). Input goes through
 * the separate command field, never through the terminal (`disableStdin`).
 * `screenReaderMode` adds xterm's accessibility tree (rows as a list plus a
 * live region); without it every output row is aria-hidden.
 *
 * Font family, font size and scrollback follow the account preferences
 * (SPEC-0009 D25): a change is applied to the open terminal through its
 * options, so the console connection and the output stay. A bundled family
 * is applied once its files are loaded, so xterm measures its cells with it.
 */
export function TerminalView({
  label,
  onReady,
  children,
}: {
  label: string;
  /**
   * Called with the sink and the terminal once it is open, and with undefined
   * when it closes; a returned function runs before the terminal is disposed.
   */
  onReady: (sink: TerminalSink | undefined, terminal: Terminal | undefined) => unknown;
  /** Overlays inside the output region (the console's "new lines" button). */
  children?: ReactNode;
}) {
  const { t } = useLingui();
  const containerRef = useRef<HTMLDivElement>(null);
  const sectionRef = useRef<HTMLElement>(null);
  const handleRef = useRef<TerminalHandle | null>(null);
  const settings = useConsoleSettings();
  const { fontFamily, fontSize, scrollback } = settings;
  const latest = useRef(settings);
  // The family the terminal and terminal.css use; it changes once the font is loaded.
  const [appliedFamily, setAppliedFamily] = useState<ConsoleFontFamily>("system");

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
    const handle: TerminalHandle = { terminal, refit, requested: "system", disposed: false };
    handleRef.current = handle;
    applyFamily(handle, latest.current.fontFamily, sectionRef, setAppliedFamily);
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
      // A font load that finishes later must not touch the disposed terminal.
      handle.disposed = true;
      handleRef.current = null;
      setAppliedFamily("system");
      terminal.dispose();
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
    if (handle === null || handle.requested === fontFamily) return;
    applyFamily(handle, fontFamily, sectionRef, setAppliedFamily);
  }, [fontFamily]);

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
      data-console-font={appliedFamily}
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
