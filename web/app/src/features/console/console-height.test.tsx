// TASK-0322 AC-02: the console box fills down to the viewport bottom and its
// bottom edge (a window splitter) resizes it with the pointer and the keys;
// the chosen height stays for this browser.
import { fireEvent, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useRef } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  CONSOLE_HEIGHT_KEY,
  CONSOLE_MAX_HEIGHT,
  CONSOLE_MIN_HEIGHT,
  ConsoleResizeHandle,
  clampConsoleHeight,
  useConsoleHeight,
} from "@/features/console/console-height";
import { renderWithProviders } from "@/test/render";

function Harness() {
  const sectionRef = useRef<HTMLElement>(null);
  const boxRef = useRef<HTMLDivElement>(null);
  const size = useConsoleHeight(boxRef, sectionRef);
  return (
    <section ref={sectionRef}>
      <div ref={boxRef} id="box" data-height={size.height} />
      <ConsoleResizeHandle
        height={size.height}
        controls="box"
        onChange={size.setStored}
        onReset={() => size.setStored(undefined)}
      />
    </section>
  );
}

function renderHarness() {
  return renderWithProviders(<Harness />);
}

const handle = () => screen.getByRole("separator", { name: "Console height" });
const now = () => Number(handle().getAttribute("aria-valuenow"));

// jsdom has no pointer capture.
beforeEach(() => {
  HTMLElement.prototype.setPointerCapture ??= () => undefined;
  HTMLElement.prototype.hasPointerCapture ??= () => false;
  HTMLElement.prototype.releasePointerCapture ??= () => undefined;
});

afterEach(() => {
  window.localStorage.clear();
  vi.restoreAllMocks();
});

describe("console height (TASK-0322)", () => {
  // Task: TASK-0322 AC-02
  it("clamps to the minimum and the maximum", () => {
    expect(clampConsoleHeight(10)).toBe(CONSOLE_MIN_HEIGHT);
    expect(clampConsoleHeight(99_999)).toBe(CONSOLE_MAX_HEIGHT);
    expect(clampConsoleHeight(500.4)).toBe(500);
  });

  // Task: TASK-0322 AC-02
  it("fits the viewport below the console's top", () => {
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
      this: HTMLElement,
    ) {
      // The probe is 100svh tall; the box starts 200 px down the page.
      if (this.className.includes("h-svh")) return DOMRect.fromRect({ height: 900 });
      if (this.id === "box") return DOMRect.fromRect({ y: 200, height: 0 });
      return DOMRect.fromRect({ y: 200, height: 16 });
    });
    renderHarness();
    // 900 - 200 (top) - 16 (the edge under the box) - 24 (bottom padding)
    expect(now()).toBe(660);
    expect(handle()).toHaveAttribute("aria-valuemin", String(CONSOLE_MIN_HEIGHT));
    expect(handle()).toHaveAttribute("aria-valuemax", String(CONSOLE_MAX_HEIGHT));
    expect(handle()).toHaveAttribute("aria-controls", "box");
  });

  // Task: TASK-0322 AC-02
  it("moves with the keys and remembers the height", async () => {
    const user = userEvent.setup();
    renderHarness();
    const start = now();
    handle().focus();
    await user.keyboard("{ArrowDown}{ArrowDown}");
    expect(now()).toBe(start + 80);
    expect(window.localStorage.getItem(CONSOLE_HEIGHT_KEY)).toBe(String(start + 80));
    await user.keyboard("{ArrowUp}");
    expect(now()).toBe(start + 40);
    await user.keyboard("{End}");
    expect(now()).toBe(CONSOLE_MAX_HEIGHT);
    await user.keyboard("{Home}");
    expect(now()).toBe(CONSOLE_MIN_HEIGHT);
    expect(handle()).toHaveAttribute("aria-valuetext", "320 pixels");
  });

  // Task: TASK-0322 AC-02
  it("starts from the stored height and a double click fits the window again", async () => {
    window.localStorage.setItem(CONSOLE_HEIGHT_KEY, "1000");
    const user = userEvent.setup();
    renderHarness();
    expect(now()).toBe(1000);
    await user.dblClick(handle());
    expect(now()).not.toBe(1000);
    expect(window.localStorage.getItem(CONSOLE_HEIGHT_KEY)).toBeNull();
  });

  // Task: TASK-0322 AC-02
  it("follows a pointer drag", () => {
    window.localStorage.setItem(CONSOLE_HEIGHT_KEY, "500");
    renderHarness();
    const edge = handle();
    fireEvent.pointerDown(edge, { button: 0, clientY: 100, pointerId: 1 });
    fireEvent.pointerMove(edge, { clientY: 250, pointerId: 1 });
    fireEvent.pointerUp(edge, { clientY: 250, pointerId: 1 });
    expect(now()).toBe(650);
    expect(window.localStorage.getItem(CONSOLE_HEIGHT_KEY)).toBe("650");
  });

  // Task: TASK-0322 AC-02
  it("works without storage", async () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new Error("blocked");
    });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("blocked");
    });
    const user = userEvent.setup();
    renderHarness();
    const start = now();
    handle().focus();
    await user.keyboard("{ArrowDown}");
    expect(now()).toBe(start + 40);
  });
});
