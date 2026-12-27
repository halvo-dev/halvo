import { useEffect, useState } from "react";

// TASK-0442 "Erstes Licht" (wow mockup 03): when a server the viewer just
// started comes up, its row marks the moment once. The state mark settles in
// (`StateMark`, `animate-state-in`) and one alpenglow hairline runs along the
// row's top edge in 600 ms (transform and opacity only, `first-light-beam` in
// styles.css). Under reduced motion there is no line; the row says "Running
// since just now" in words instead, for a minute. The line never loops and
// never plays on a first render or for a change nobody here asked for.

/** How long the row says "running since just now" before the normal uptime. */
export const FIRST_LIGHT_FRESH_MS = 60_000;

export interface FirstLight {
  /** Counts the moments; the sweep is keyed by it so a new moment plays again. */
  moment: number;
  /** Within the minute after the moment: the row shows the fresh line. */
  fresh: boolean;
  /** The ID of the start command that lit last, so a view can tell its result from later ones. */
  lit: number | undefined;
}

/**
 * Watches one server's "running" flag. `armed` returns the ID of the viewer's
 * own start command (undefined without one); it is read only when the flag
 * turns on, so it may read a module store (power-intent.ts) that React does
 * not track. The first time the server turns running while armed with that
 * ID, the moment lights once. Later changes (another viewer's restart, a
 * background refresh) do not light again until the viewer sends a new start
 * command.
 */
export function useFirstLight(running: boolean, armed: () => number | undefined): FirstLight {
  // React's "changed since the last render" pattern (as in StateMark): the
  // previous value is state, compared during render, so a first render never
  // counts as a change.
  const [seen, setSeen] = useState(running);
  const [used, setUsed] = useState<number | undefined>(undefined);
  const [moment, setMoment] = useState(0);
  const [fresh, setFresh] = useState(false);
  if (seen !== running) {
    setSeen(running);
    const id = running ? armed() : undefined;
    if (id !== undefined && used !== id) {
      setUsed(id);
      setMoment(moment + 1);
      setFresh(true);
    }
  }
  if (!running && fresh) setFresh(false);

  useEffect(() => {
    if (moment === 0) return;
    const timer = window.setTimeout(() => setFresh(false), FIRST_LIGHT_FRESH_MS);
    return () => window.clearTimeout(timer);
  }, [moment]);

  return { moment, fresh, lit: used };
}

/**
 * The hairline on the top edge of the nearest positioned ancestor (the table
 * row). Decorative: the row's status line says what happened. Hidden under
 * reduced motion; it takes no space.
 */
export function FirstLightSweep({ moment }: { moment: number }) {
  if (moment === 0) return null;
  return (
    <span
      aria-hidden="true"
      data-first-light=""
      className="pointer-events-none absolute inset-x-0 -top-px z-[1] h-0.5 overflow-hidden motion-reduce:hidden rtl:-scale-x-100"
    >
      <span key={moment} className="first-light-beam" />
    </span>
  );
}
