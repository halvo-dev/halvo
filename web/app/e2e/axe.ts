import AxeBuilder from "@axe-core/playwright";
import { expect, type Page } from "@playwright/test";

/**
 * Waits until no finite animation or transition runs (a dialog fading in or
 * out, a button's colour transition). axe measures the colours of the moment;
 * mid-transition values are no real state and made contrast checks flaky.
 * Infinite animations (spinners, skeleton pulses) are their own state and are
 * not waited for.
 */
export async function waitForAnimations(page: Page): Promise<void> {
  await page.waitForFunction(() =>
    document
      .getAnimations()
      .every(
        (animation) =>
          animation.playState !== "running" ||
          animation.effect?.getComputedTiming().iterations === Number.POSITIVE_INFINITY,
      ),
  );
}

/**
 * TASK-0253: the app header is sticky. Content that a test scrolled under it
 * counts as "partially obscured" for axe's target-size rule, although the
 * user scrolls it back out at will. Every scan therefore starts at the top
 * of the page; the rules themselves are unchanged.
 */
async function scrollToTop(page: Page): Promise<void> {
  await page.evaluate(
    () =>
      new Promise((resolve) => {
        window.scrollTo({ top: 0, behavior: "instant" });
        requestAnimationFrame(() => requestAnimationFrame(resolve));
      }),
  );
}

export async function expectNoAxeViolations(page: Page): Promise<void> {
  await scrollToTop(page);
  await waitForAnimations(page);
  const results = await new AxeBuilder({ page })
    .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa", "best-practice"])
    .analyze();
  expect(results.violations).toEqual([]);
}

export async function expectNoHorizontalScroll(page: Page): Promise<void> {
  const overflow = await page.evaluate(
    () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
  );
  expect(overflow).toBeLessThanOrEqual(0);
}

/**
 * axe with an open Base UI menu or popover. Base UI wraps the popup and its
 * portal in focus guards (`data-base-ui-focus-guard`: empty, aria-hidden spans
 * with tabindex 0, an inside and an outside pair, so their number depends on
 * the portal structure). They only hand focus back into the popup and are
 * never a stop the user lands on, but axe's aria-hidden-focus rule cannot
 * tell. Only they are left out, and each one is checked to be such an empty
 * sentinel, so the exclusion cannot silently cover real content; everything
 * else of the page and the popup is checked.
 */
export async function expectNoAxeViolationsWithOpenMenu(page: Page): Promise<void> {
  await scrollToTop(page);
  await waitForAnimations(page);
  const guards = await page
    .locator("[data-base-ui-focus-guard]")
    .evaluateAll((elements) =>
      elements.map(
        (element) =>
          `${element.tagName} aria-hidden=${element.getAttribute("aria-hidden")} children=${element.childNodes.length}`,
      ),
    );
  expect(guards.length).toBeGreaterThanOrEqual(2);
  for (const guard of guards) expect(guard).toBe("SPAN aria-hidden=true children=0");
  const results = await new AxeBuilder({ page })
    .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa", "best-practice"])
    .exclude("[data-base-ui-focus-guard]")
    .analyze();
  expect(results.violations).toEqual([]);
}
