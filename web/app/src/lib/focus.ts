import type { AnyRouter } from "@tanstack/react-router";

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
