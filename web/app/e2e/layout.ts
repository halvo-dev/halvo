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

/** What layoutFaults found, one readable line per fault. */
interface LayoutFaults {
  /** Text that its own box clips. Names and data (translate="no") may be shortened by design. */
  cut: string[];
  /** Text that sticks out of the block around it, where nothing scrolls. */
  spilled: string[];
  /** Two texts of the same layer on top of each other. */
  overlapping: string[];
  /** Addresses and paths that break inside a word where the browser may add a hyphen. */
  hyphenated: string[];
}

/**
 * TASK-0608: the faults of a layout with long texts that a look at the page
 * would find, measured on the rendered lines of every visible text. Text
 * without a box of its own (screen-reader-only, aria-hidden, inert) and the
 * terminal are left out. The page scroll is expectNoHorizontalScroll's part.
 */
export async function layoutFaults(page: Page): Promise<LayoutFaults> {
  return page.evaluate(() => {
    interface Line {
      node: Node;
      layer: Element | null;
      left: number;
      right: number;
      top: number;
      bottom: number;
    }
    const cut = new Set<string>();
    const spilled = new Set<string>();
    const overlapping = new Set<string>();
    const hyphenated = new Set<string>();
    const lines: Line[] = [];
    const say = (text: string | null) => (text ?? "").replace(/\s+/g, " ").trim().slice(0, 80);
    const clips = (overflow: string) => overflow === "hidden" || overflow === "clip";
    const range = document.createRange();

    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const element = node.parentElement;
      if (element === null || say(node.textContent) === "") continue;
      if (element.closest('[aria-hidden="true"], [inert], .xterm, .sr-only, option') !== null) {
        continue;
      }
      if (!element.checkVisibility({ opacityProperty: true, visibilityProperty: true })) continue;
      range.selectNodeContents(node);
      const rects = [...range.getClientRects()].filter((rect) => rect.width > 0 && rect.height > 0);
      if (rects.length === 0) continue;
      const left = Math.min(...rects.map((rect) => rect.left));
      const right = Math.max(...rects.map((rect) => rect.right));

      const clip = {
        left: Number.NEGATIVE_INFINITY,
        right: Number.POSITIVE_INFINITY,
        top: Number.NEGATIVE_INFINITY,
        bottom: Number.POSITIVE_INFINITY,
      };
      let layer: Element | null = null;
      let scrolls = false;
      let free = false;
      let screenReaderOnly = false;
      let sticksOut = false;
      let isCut = false;
      for (
        let box: Element | null = element;
        box !== null && box !== document.body;
        box = box.parentElement
      ) {
        const style = getComputedStyle(box);
        const rect = box.getBoundingClientRect();
        if (style.overflowX === "auto" || style.overflowX === "scroll") scrolls = true;
        const clipped = style.overflowX !== "visible" || style.overflowY !== "visible";
        if (clipped && (rect.width <= 1 || rect.height <= 1)) screenReaderOnly = true;
        // A box of no width takes its text out of the row on purpose (PageHeader).
        if (rect.width === 0) free = true;
        const block = style.display !== "inline" && style.display !== "contents";
        const outside = right > rect.right + 1 || left < rect.left - 1;
        if (block && outside && !scrolls && !free) {
          if (clips(style.overflowX)) isCut = free = true;
          else sticksOut = true;
        }
        if (clipped) {
          clip.left = Math.max(clip.left, rect.left);
          clip.right = Math.min(clip.right, rect.right);
          clip.top = Math.max(clip.top, rect.top);
          clip.bottom = Math.min(clip.bottom, rect.bottom);
        }
        const floats =
          style.position === "fixed" ||
          style.position === "sticky" ||
          box.matches('[role="dialog"], [role="alertdialog"], [popover]');
        if (layer === null && floats) layer = box;
      }
      if (screenReaderOnly) continue;

      const style = getComputedStyle(element);
      if (clips(style.overflowY) && element.scrollHeight > element.clientHeight + 1) isCut = true;
      if (isCut && element.closest('[translate="no"]') === null) {
        cut.add(say(element.textContent));
      }
      if (sticksOut) spilled.add(say(node.textContent));

      if (style.hyphens === "auto") {
        const text = node.textContent ?? "";
        // Mail addresses, host names and paths.
        const addresses =
          /[\w.+-]+@[\w-]+(?:\.[\w-]+)+|\b(?:[a-z0-9-]+\.)+[a-z]{2,}\b|(?<![\w<])\/[\w./-]+/g;
        for (const { 0: address, index } of text.matchAll(addresses)) {
          let line: number | undefined;
          for (let at = 0; at < address.length; at += 1) {
            range.setStart(node, index + at);
            range.setEnd(node, index + at + 1);
            const { top } = range.getBoundingClientRect();
            const inWord = /^[a-z0-9]{2}$/i.test(address.slice(Math.max(at - 1, 0), at + 1));
            if (line !== undefined && top > line + 4 && inWord) {
              hyphenated.add(`${address.slice(0, at)}|${address.slice(at)}`);
            }
            line = top;
          }
        }
      }

      for (const rect of rects) {
        const line = {
          node,
          layer,
          left: Math.max(rect.left, clip.left),
          right: Math.min(rect.right, clip.right),
          top: Math.max(rect.top, clip.top),
          bottom: Math.min(rect.bottom, clip.bottom),
        };
        if (line.right - line.left > 1 && line.bottom - line.top > 1) lines.push(line);
      }
    }

    for (const [index, a] of lines.entries()) {
      for (const b of lines.slice(index + 1)) {
        if (a.node === b.node || a.layer !== b.layer) continue;
        const width = Math.min(a.right, b.right) - Math.max(a.left, b.left);
        const height = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top);
        // Line boxes of one paragraph touch; texts on top of each other share most of a line.
        if (width > 2 && height > 0.4 * Math.min(a.bottom - a.top, b.bottom - b.top)) {
          overlapping.add(`${say(a.node.textContent)} × ${say(b.node.textContent)}`);
        }
      }
    }
    return {
      cut: [...cut],
      spilled: [...spilled],
      overlapping: [...overlapping],
      hyphenated: [...hyphenated],
    };
  });
}

export async function expectNoLayoutFaults(page: Page): Promise<void> {
  expect(await layoutFaults(page)).toEqual({
    cut: [],
    spilled: [],
    overlapping: [],
    hyphenated: [],
  });
}
