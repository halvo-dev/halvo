// Waiting for CSS animations and transitions before a measurement (TASK-0038).
//
// The SPA's dialogs fade and zoom in over 150 ms. axe-core measures colour
// contrast with the opacity of the moment, so a scan during the fade-in
// reports text that has full contrast at rest (the editor conflict dialog's
// description and its destructive button at 68–80 % opacity).

import type { Page } from "@playwright/test";

/** Upper bound for the wait; a paused animation never finishes. */
export const SETTLE_TIMEOUT_MS = 5_000;

/**
 * Resolves when every finite animation and transition of the page (shadow
 * roots included) has finished, or after `timeoutMs`. Infinite ones, such as
 * a loading spinner, are not waited for.
 */
export async function settleAnimations(page: Page, timeoutMs = SETTLE_TIMEOUT_MS): Promise<void> {
  await page.evaluate(async (limit) => {
    const finite = document.getAnimations().filter((a) => {
      const end = a.effect?.getComputedTiming().endTime;
      return a.playState !== "finished" && typeof end === "number" && Number.isFinite(end);
    });
    await Promise.race([
      Promise.all(finite.map((a) => a.finished.catch(() => undefined))),
      new Promise((resolve) => setTimeout(resolve, limit)),
    ]);
  }, timeoutMs);
}

/**
 * Records every transition and animation that starts in the page until the
 * returned function is called, which stops recording and returns them (one
 * "<element> <property or animation name>" each). A scan that overlapped one
 * measured a page in motion, e.g. the console's "Send" button fading from
 * disabled to enabled while its socket connects (TASK-0038 follow-up).
 */
export async function watchMotion(page: Page): Promise<() => Promise<string[]>> {
  await page.evaluate(() => {
    const seen: string[] = [];
    const describe = (el: EventTarget | null): string => {
      if (!(el instanceof Element)) return "?";
      const id = el.id === "" ? "" : `#${el.id}`;
      const type = el.getAttribute("type");
      return `${el.tagName.toLowerCase()}${id}${type === null ? "" : `[type="${type}"]`}`;
    };
    const onTransition = (e: TransitionEvent) =>
      seen.push(`${describe(e.target)} ${e.propertyName}`);
    const onAnimation = (e: AnimationEvent) =>
      seen.push(`${describe(e.target)} ${e.animationName}`);
    document.addEventListener("transitionrun", onTransition, true);
    document.addEventListener("animationstart", onAnimation, true);
    (window as unknown as { __halvoMotion?: () => string[] }).__halvoMotion = () => {
      document.removeEventListener("transitionrun", onTransition, true);
      document.removeEventListener("animationstart", onAnimation, true);
      return seen;
    };
  });
  return () =>
    page.evaluate(() => {
      const w = window as unknown as { __halvoMotion?: () => string[] };
      const stop = w.__halvoMotion;
      w.__halvoMotion = undefined;
      // A navigation during the scan dropped the recorder: that is motion too.
      return stop === undefined ? ["navigation"] : stop();
    });
}
