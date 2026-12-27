// Task: TASK-0602 AC-02
import { render } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { SectionTabs } from "@/components/layout/section-tabs";

afterEach(() => {
  vi.restoreAllMocks();
  document.documentElement.lang = "en";
});

/** A row from 0 to 300 px whose current tab lies at `left` to `right` on the screen. */
function scrolled(lang: string, left: number, right: number): number {
  document.documentElement.lang = lang;
  vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
    const [from, to] = this.tagName === "UL" ? [0, 300] : [left, right];
    return new DOMRect(from, 0, to - from, 40);
  });
  const { container } = render(
    <SectionTabs label="Sections">
      <li>
        <a href="/a" aria-current="page">
          Mail
        </a>
      </li>
    </SectionTabs>,
  );
  return container.querySelector("ul")?.scrollLeft ?? Number.NaN;
}

it.each([
  ["en", 400, 480, 384],
  ["ar", -180, -100, -384],
  ["en", 100, 180, 0],
  ["ar", 100, 180, 0],
])("%s: a tab from %i to %i scrolls the row by %i px", (lang, left, right, by) => {
  expect(scrolled(lang, left, right)).toBe(by);
});
