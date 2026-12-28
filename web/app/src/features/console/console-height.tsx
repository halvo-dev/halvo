// TASK-0322: the console fills the page down to the bottom of the viewport and
// can be made taller (or shorter, down to a minimum) by dragging its bottom
// edge. The edge is a WAI-ARIA window splitter (`role="separator"`, focusable,
// `aria-valuenow`): ArrowDown/ArrowUp change the height by one step (PageDown/
// PageUp by a large one), Home sets the minimum and End the maximum. The height
// the person chose stays for this browser (localStorage); a double click on
// the edge returns to "fill the window".
import { useLingui } from "@lingui/react/macro";
import {
  type KeyboardEvent,
  type PointerEvent,
  type RefObject,
  useCallback,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { cn } from "@/lib/utils";

export const CONSOLE_HEIGHT_KEY = "halvo.console.height";
/** 20 rem: the header, about ten lines of output and the command field. */
export const CONSOLE_MIN_HEIGHT = 320;
export const CONSOLE_MAX_HEIGHT = 2400;
const STEP = 40;
const LARGE_STEP = 200;
/** On a phone the tiles come first: the console then gets this share of the screen. */
const PHONE_SHARE = 0.6;
const PHONE_WIDTH = 768;
/** Room under the console for the page's bottom padding, in CSS px. */
const BOTTOM_GAP = 24;

export function clampConsoleHeight(value: number): number {
  return Math.round(Math.min(CONSOLE_MAX_HEIGHT, Math.max(CONSOLE_MIN_HEIGHT, value)));
}

function readStored(): number | undefined {
  try {
    const raw = window.localStorage.getItem(CONSOLE_HEIGHT_KEY);
    if (raw === null) return undefined;
    const value = Number(raw);
    return Number.isFinite(value) ? clampConsoleHeight(value) : undefined;
  } catch {
    return undefined;
  }
}

function writeStored(value: number | undefined): void {
  try {
    if (value === undefined) window.localStorage.removeItem(CONSOLE_HEIGHT_KEY);
    else window.localStorage.setItem(CONSOLE_HEIGHT_KEY, String(value));
  } catch {
    // Private mode or blocked storage: the height lasts until the page closes.
  }
}

/**
 * The fitted height: from the console's top to the bottom of the small
 * viewport (`100svh`, so the console does not jump while a phone's address bar
 * shows and hides), minus what sits under the console inside its section and
 * the page's bottom padding. Measured with a fixed `h-svh` probe, because
 * `innerHeight` follows the dynamic viewport. On a phone the console starts low
 * on the first screen, so what is left there would be a few lines only: it gets
 * PHONE_SHARE of the screen and is read after a short scroll.
 */
function fittedHeight(box: HTMLElement, below: number, probe: HTMLElement): number {
  const top = box.getBoundingClientRect().top + window.scrollY;
  const viewport = probe.getBoundingClientRect().height || window.innerHeight;
  const left = viewport - top - below - BOTTOM_GAP;
  return clampConsoleHeight(
    window.innerWidth < PHONE_WIDTH ? Math.max(left, viewport * PHONE_SHARE) : left,
  );
}

/**
 * The console box's height: the stored choice, else the fitted height.
 * `below` is the space between the box and the bottom of its section (the
 * resize edge and the keyboard hint).
 */
export function useConsoleHeight(
  boxRef: RefObject<HTMLElement | null>,
  sectionRef: RefObject<HTMLElement | null>,
) {
  const [stored, setStoredState] = useState<number | undefined>(readStored);
  const [fitted, setFitted] = useState<number>(CONSOLE_MIN_HEIGHT);
  const probeRef = useRef<HTMLDivElement | null>(null);

  useLayoutEffect(() => {
    const box = boxRef.current;
    const section = sectionRef.current;
    if (box === null || section === null) return;
    const probe = document.createElement("div");
    probe.setAttribute("aria-hidden", "true");
    probe.className = "pointer-events-none invisible fixed top-0 start-0 h-svh w-0";
    document.body.append(probe);
    probeRef.current = probe;
    const update = () => {
      const below = Math.max(
        0,
        section.getBoundingClientRect().bottom - box.getBoundingClientRect().bottom,
      );
      setFitted(fittedHeight(box, below, probe));
    };
    update();
    window.addEventListener("resize", update);
    // Anything above the console that grows or shrinks moves its top: a notice
    // inside its section (the trust hint, a paused output) changes the
    // section's size, a banner above the page changes the body's size.
    const observer = typeof ResizeObserver === "function" ? new ResizeObserver(update) : undefined;
    observer?.observe(document.body);
    observer?.observe(section);
    observer?.observe(probe);
    return () => {
      window.removeEventListener("resize", update);
      observer?.disconnect();
      probe.remove();
      probeRef.current = null;
    };
  }, [boxRef, sectionRef]);

  const setStored = useCallback((value: number | undefined) => {
    const next = value === undefined ? undefined : clampConsoleHeight(value);
    setStoredState(next);
    writeStored(next);
  }, []);

  return { height: stored ?? fitted, stored, fitted, setStored };
}

/** The bottom edge of the console box: drag it, or focus it and use the keys. */
export function ConsoleResizeHandle({
  height,
  controls,
  onChange,
  onReset,
}: {
  height: number;
  /** The id of the console box. */
  controls: string;
  onChange: (value: number) => void;
  onReset: () => void;
}) {
  const { t, i18n } = useLingui();
  const pixels = i18n.number(height);
  const drag = useRef<{ startY: number; startHeight: number } | undefined>(undefined);

  function onKeyDown(event: KeyboardEvent<HTMLHRElement>) {
    let next: number | undefined;
    switch (event.key) {
      case "ArrowDown":
        next = height + STEP;
        break;
      case "ArrowUp":
        next = height - STEP;
        break;
      case "PageDown":
        next = height + LARGE_STEP;
        break;
      case "PageUp":
        next = height - LARGE_STEP;
        break;
      case "Home":
        next = CONSOLE_MIN_HEIGHT;
        break;
      case "End":
        next = CONSOLE_MAX_HEIGHT;
        break;
    }
    if (next === undefined) return;
    event.preventDefault();
    onChange(clampConsoleHeight(next));
  }

  function onPointerDown(event: PointerEvent<HTMLHRElement>) {
    if (event.button !== 0) return;
    event.preventDefault();
    event.currentTarget.setPointerCapture(event.pointerId);
    event.currentTarget.focus({ preventScroll: true });
    drag.current = { startY: event.clientY, startHeight: height };
  }

  function onPointerMove(event: PointerEvent<HTMLHRElement>) {
    const start = drag.current;
    if (start === undefined) return;
    onChange(clampConsoleHeight(start.startHeight + event.clientY - start.startY));
  }

  function onPointerEnd(event: PointerEvent<HTMLHRElement>) {
    if (drag.current === undefined) return;
    drag.current = undefined;
    if (event.currentTarget.hasPointerCapture(event.pointerId)) {
      event.currentTarget.releasePointerCapture(event.pointerId);
    }
  }

  return (
    // An <hr> is a separator; focusable and with a value it is a window
    // splitter. The grip is a centred 3 rem bar drawn as a background.
    <hr
      aria-orientation="horizontal"
      aria-label={t`Console height`}
      aria-controls={controls}
      aria-valuenow={height}
      aria-valuemin={CONSOLE_MIN_HEIGHT}
      aria-valuemax={CONSOLE_MAX_HEIGHT}
      aria-valuetext={t`${pixels} pixels`}
      tabIndex={0}
      title={t`Drag to resize the console. Double-click to fit it to the window.`}
      onKeyDown={onKeyDown}
      onPointerDown={onPointerDown}
      onPointerMove={onPointerMove}
      onPointerUp={onPointerEnd}
      onPointerCancel={onPointerEnd}
      onDoubleClick={onReset}
      data-console-resize=""
      className={cn(
        "m-0 h-4 w-full cursor-row-resize touch-none rounded-sm border-0 select-none pointer-coarse:h-6",
        "bg-[linear-gradient(var(--grip),var(--grip))] bg-[length:3rem_4px] bg-center bg-no-repeat [--grip:var(--color-border-strong)]",
        "hover:[--grip:var(--color-muted-foreground)] focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring focus-visible:[--grip:var(--color-primary)]",
      )}
    />
  );
}
