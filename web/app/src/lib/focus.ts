import type { AnyRouter } from "@tanstack/react-router";
import { type RefObject, useCallback, useEffect, useRef } from "react";

/**
 * Headings (and short text) that take programmatic focus after navigation or
 * a step change. The global 2 px ring read like a selected text box on a
 * heading (page audit §3.9), so a focused heading is underlined instead: a
 * 2 px line in `--ring` (3:1 on every surface, like the ring) under the text,
 * which keeps the focus visible (WCAG 2.4.7) without a box. The outline stays
 * in the cascade with a transparent colour, so forced-colours mode, which
 * replaces outline colours and drops custom decoration colours, still draws a
 * system-coloured ring. `styles.css` gives an `<h1>` without this class
 * (focused by `focusHeadingOnNavigation`) the same look.
 */
export const headingFocusClass =
  "rounded-sm outline-offset-4 focus-visible:outline-transparent focus-visible:underline focus-visible:decoration-ring focus-visible:decoration-2 focus-visible:underline-offset-[0.2em]";

/**
 * Regions and list entries that take programmatic focus (a settings section
 * reached from its nav link, a webhook delivery opened by link): an underline
 * would run through all their text, so they keep the global ring, offset
 * from the content.
 */
export const regionFocusClass =
  "rounded-sm outline-none focus-visible:outline-solid focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-ring";

/**
 * After every client-side navigation to another path, moves focus to the page's
 * `<h1>` so keyboard and screen-reader users start at the new content (05 §3).
 * Only the focus moves: the router has already scrolled (to the top of a new
 * page, to a link's hash target, or on back and forward to the position the
 * page had), and a scrolling focus would undo that.
 * Returns the unsubscribe function.
 */
export function focusHeadingOnNavigation(router: AnyRouter): () => void {
  return router.subscribe("onRendered", (event) => {
    if (event.fromLocation === undefined || !event.pathChanged) return;
    const heading = document.querySelector<HTMLElement>("main h1");
    if (heading === null) return;
    if (!heading.hasAttribute("tabindex")) heading.setAttribute("tabindex", "-1");
    heading.focus({ preventScroll: true });
  });
}

/** Content a modal dialog hides from assistive technology while it is open. */
const HIDDEN_CONTENT = '[aria-hidden="true"], [inert]';
/** How long a heading focus waits for a modal in front of its panel to close. */
export const HEADING_FOCUS_WAIT_MS = 5000;

/**
 * Moves focus to a panel's heading one frame after the panel appears, so it
 * lands after a closing dialog has returned the focus to its trigger. It
 * never takes the focus from inside `panel` (the element the panel renders):
 * on a slow machine the frame can come after the user, or a test, already
 * focused a control there, and a key press would then reach the heading.
 *
 * WCAG 2.4.3, 4.1.2: a panel can appear behind a modal that is still open (a
 * confirmation that waits for a refetch), where the page is aria-hidden or
 * inert. Only such a hiding ancestor of `panel` counts, not hidden markup
 * inside it. The focus then waits, frame by frame and for at most
 * `HEADING_FOCUS_WAIT_MS`, until the panel is exposed again, and one frame
 * more. The element that holds the focus in the first exposed frame is the
 * one the closing modal returned it to; the heading takes the focus only
 * from that element, the page, nothing, or the panel itself, never from a
 * control the user moved to. After the bound it gives up silently, and the
 * focus stays where the modal returned it.
 */
export function useDeferredHeadingFocus(
  heading: RefObject<HTMLElement | null>,
  panel: RefObject<HTMLElement | null>,
): void {
  useEffect(() => {
    let frame = 0;
    let start: number | undefined;
    let hidden = false;
    // Set in the first exposed frame after a hiding: where the modal returned the focus.
    let returned: { element: Element | null } | undefined;
    const step = (now: number) => {
      if (start === undefined) start = now;
      const target = heading.current;
      if (target === null) return;
      const active = document.activeElement;
      if ((panel.current ?? target).closest(HIDDEN_CONTENT) !== null) {
        if (now - start >= HEADING_FOCUS_WAIT_MS) return;
        hidden = true;
        frame = requestAnimationFrame(step);
        return;
      }
      if (hidden) {
        hidden = false;
        returned = { element: active };
        frame = requestAnimationFrame(step);
        return;
      }
      if (returned === undefined) {
        if (panel.current?.contains(active)) return;
      } else {
        if (active !== panel.current && panel.current?.contains(active)) return;
        const unowned = active === null || active === document.body || active === panel.current;
        if (!unowned && active !== returned.element) return; // The user moved on.
      }
      target.focus();
    };
    frame = requestAnimationFrame(step);
    return () => cancelAnimationFrame(frame);
  }, [heading, panel]);
}

/** How many frames a focus return keeps watching its target (about 0.5 s at 60 Hz). */
export const FOCUS_RETURN_FRAMES = 30;
/** How often a focus return follows a target that a later render replaced. */
const FOCUS_RETURN_RETRIES = 2;

/**
 * WCAG 2.4.3 for a panel that its own button dismisses (a secret shown once):
 * without this the focus falls to the page. Call the returned function in
 * the dismiss handler with the targets in order of preference, usually the
 * control that opened the panel and then the section heading (with
 * `tabIndex={-1}`). The refs are read when a frame fires, never before.
 *
 * One frame later, after the render, the first target in the document takes
 * the focus, but only while nobody else has it: `document.activeElement` is
 * the page, nothing, or still the dismissing control. A focus the user moved
 * elsewhere is never taken, whatever the markup.
 *
 * A render shortly after (a list request that answers late) can replace the
 * focused target, which drops the focus to the page. For
 * `FOCUS_RETURN_FRAMES` frames the return watches for that and follows the
 * new first target, at most twice.
 */
export function useFocusReturn(): (...targets: readonly RefObject<HTMLElement | null>[]) => void {
  const frame = useRef(0);
  useEffect(() => () => cancelAnimationFrame(frame.current), []);
  return useCallback((...targets: readonly RefObject<HTMLElement | null>[]) => {
    cancelAnimationFrame(frame.current);
    const dismissing = document.activeElement;
    let focused: HTMLElement | undefined;
    let retries = 0;
    let frames = 0;
    const step = () => {
      frames += 1;
      const active = document.activeElement;
      const unowned = active === null || active === document.body || active === dismissing;
      if (focused?.isConnected === true) {
        if (active !== focused) return; // The user moved on.
      } else {
        if (!unowned) return;
        if (focused !== undefined && retries >= FOCUS_RETURN_RETRIES) return;
        const target = targets.map((ref) => ref.current).find((element) => element?.isConnected);
        if (target !== null && target !== undefined) {
          if (focused !== undefined) retries += 1;
          target.focus();
          focused = target;
        }
      }
      if (frames < FOCUS_RETURN_FRAMES) frame.current = requestAnimationFrame(step);
    };
    frame.current = requestAnimationFrame(step);
  }, []);
}
