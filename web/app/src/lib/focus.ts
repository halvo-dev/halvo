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
 * Returns the unsubscribe function.
 */
export function focusHeadingOnNavigation(router: AnyRouter): () => void {
  return router.subscribe("onRendered", (event) => {
    if (event.fromLocation === undefined || !event.pathChanged) return;
    const heading = document.querySelector<HTMLElement>("main h1");
    if (heading === null) return;
    if (!heading.hasAttribute("tabindex")) heading.setAttribute("tabindex", "-1");
    heading.focus();
  });
}

/**
 * Focuses `element` unless the focus is already inside the region it belongs
 * to (its closest `<section>`): on a slow machine a deferred frame can come
 * after the user, or a test, already focused a control there, and a key press
 * would then reach the wrong element.
 */
function focusUnlessInside(element: HTMLElement): void {
  const region = element.closest("section") ?? element;
  if (region.contains(document.activeElement)) return;
  element.focus();
}

/**
 * Moves focus to a panel's heading one frame after the panel appears, so it
 * lands after a closing dialog has returned the focus to its trigger, but
 * never away from a control in the panel (`focusUnlessInside`).
 */
export function useDeferredHeadingFocus(heading: RefObject<HTMLElement | null>): void {
  useEffect(() => {
    const frame = requestAnimationFrame(() => {
      if (heading.current !== null) focusUnlessInside(heading.current);
    });
    return () => cancelAnimationFrame(frame);
  }, [heading]);
}

/**
 * WCAG 2.4.3 for a panel that its own button dismisses (a secret shown once):
 * without this the focus falls to the page. Call the returned function in
 * the dismiss handler with the targets in order of preference, usually the
 * control that opened the panel and then the section heading (with
 * `tabIndex={-1}`). One frame later, after the render, the first target in
 * the document takes the focus (`focusUnlessInside`).
 */
export function useFocusReturn(): (...targets: readonly RefObject<HTMLElement | null>[]) => void {
  const frame = useRef(0);
  useEffect(() => () => cancelAnimationFrame(frame.current), []);
  return useCallback((...targets: readonly RefObject<HTMLElement | null>[]) => {
    cancelAnimationFrame(frame.current);
    frame.current = requestAnimationFrame(() => {
      const target = targets.map((ref) => ref.current).find((element) => element?.isConnected);
      if (target !== null && target !== undefined) focusUnlessInside(target);
    });
  }, []);
}
