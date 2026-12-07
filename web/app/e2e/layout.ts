// SPEC-0013 D18 (TASK-0125): the layout checks of the pseudo-locale run. The
// project `mock-en-XA` renders every English text accented, bracketed and
// 40 % longer (src/mocks/pseudo-text.ts); a text box that clips its content
// is a truncation, and `ui` finds texts in both projects.
import { expect, type Page, type TestInfo } from "@playwright/test";
import { PSEUDO_LOCALE, pseudoPattern } from "../src/mocks/pseudo-text";

export function isPseudoLocale(testInfo: TestInfo): boolean {
  return testInfo.project.use.locale === PSEUDO_LOCALE;
}

/**
 * A UI text of the English catalog as the project renders it: the string
 * itself, or under en-XA a pattern of its pseudo form. Only for texts that
 * come from the catalog alone (no data values inside).
 */
export function uiText(testInfo: TestInfo): (english: string) => string | RegExp {
  return (english) => (isPseudoLocale(testInfo) ? pseudoPattern(english) : english);
}

/** The same as a pattern that may be part of a longer name. */
export function uiPart(testInfo: TestInfo): (english: string) => RegExp {
  return (english) =>
    isPseudoLocale(testInfo)
      ? pseudoPattern(english, { exact: false })
      : new RegExp(english.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"));
}

/**
 * Every visible element with its own text that clips it (overflow hidden or
 * clip, or an ellipsis) while its content is wider or taller than its box.
 * Text that overflows a fixed-size box without clipping is not found here; it
 * shows up as horizontal page overflow in the 320 px check
 * (expectNoHorizontalScroll), which every layout state runs as well.
 * Screen-reader-only text (1 px boxes), inert and aria-hidden parts and the
 * terminal are left out.
 */
export async function truncatedTexts(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const found: string[] = [];
    for (const element of document.body.querySelectorAll<HTMLElement>("*")) {
      // Screen-reader-only text (the skip link until it has focus) is clipped by design.
      if (element.closest('[aria-hidden="true"], [inert], .xterm, .sr-only') !== null) continue;
      const ownText = [...element.childNodes].some(
        (node) => node.nodeType === Node.TEXT_NODE && (node.textContent ?? "").trim() !== "",
      );
      if (!ownText) continue;
      const box = element.getBoundingClientRect();
      if (box.width <= 1 || box.height <= 1) continue;
      const style = getComputedStyle(element);
      if (style.visibility === "hidden" || style.display === "none") continue;
      const clipsX =
        style.overflowX === "hidden" ||
        style.overflowX === "clip" ||
        style.textOverflow === "ellipsis";
      const clipsY = style.overflowY === "hidden" || style.overflowY === "clip";
      const wide = clipsX && element.scrollWidth > element.clientWidth + 1;
      const tall = clipsY && element.scrollHeight > element.clientHeight + 1;
      if (wide || tall) {
        const text = (element.textContent ?? "").trim().slice(0, 80);
        found.push(`${element.tagName.toLowerCase()}: ${text}`);
      }
    }
    return found;
  });
}

export async function expectNoTruncation(page: Page): Promise<void> {
  expect(await truncatedTexts(page)).toEqual([]);
}
