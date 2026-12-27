import { act, renderHook } from "@testing-library/react";
import type { Terminal } from "@xterm/xterm";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { TerminalSink } from "@/features/console/terminal-view";
import { useConsoleView } from "@/features/console/use-console-view";

/**
 * A terminal with 100 rows of scrollback whose height change moves the
 * viewport, and an animation-frame queue the test runs by hand.
 */
function setup() {
  const active = { viewportY: 10, baseY: 100, length: 0, getNullCell: () => undefined };
  let onScroll = () => {};
  let onResize = () => {};
  const disposable = { dispose() {} };
  // xterm's own scroll position: at the end already, `scrollToBottom` does nothing.
  const own = { atEnd: false };
  const region = document.createElement("section");
  const element = region.appendChild(document.createElement("div"));
  const terminal = {
    element,
    cols: 80,
    rows: 24,
    buffer: { active },
    onScroll(listener: () => void) {
      onScroll = listener;
      return disposable;
    },
    onResize(listener: () => void) {
      onResize = listener;
      return disposable;
    },
    onSelectionChange: () => disposable,
    registerLinkProvider: () => disposable,
    write(_text: string, done: () => void) {
      done();
    },
    scrollToLine(line: number) {
      active.viewportY = line;
      onScroll();
    },
    scrollToBottom() {
      if (!own.atEnd) this.scrollToLine(active.baseY);
    },
    scrollLines(amount: number) {
      own.atEnd = false;
      this.scrollToLine(active.viewportY + amount);
    },
  };
  const stream: { sink: TerminalSink | undefined } = { sink: undefined };
  const { result } = renderHook(() =>
    useConsoleView((sink) => {
      stream.sink = sink;
    }),
  );
  act(() => {
    result.current.onTerminal({ reset() {}, writeLines() {} }, terminal as unknown as Terminal);
    // The reader has scrolled up.
    region.dispatchEvent(new Event("wheel"));
    onScroll();
  });
  return {
    active,
    own,
    result,
    region,
    resize: () => onResize(),
    /** What xterm does by itself some frames after a new size. */
    drift(line: number) {
      active.viewportY = line;
      onScroll();
    },
    write: (line: string) => stream.sink?.writeLines([line]),
  };
}

describe("the reading position after a height change", () => {
  const frames = new Map<number, FrameRequestCallback>();
  let nextFrame = 0;
  const runFrames = () =>
    act(() => {
      const queued = [...frames.values()];
      frames.clear();
      for (const run of queued) run(0);
    });

  beforeEach(() => {
    frames.clear();
    vi.stubGlobal("requestAnimationFrame", (run: FrameRequestCallback) => {
      nextFrame += 1;
      frames.set(nextFrame, run);
      return nextFrame;
    });
    vi.stubGlobal("cancelAnimationFrame", (id: number) => frames.delete(id));
  });
  afterEach(() => vi.unstubAllGlobals());

  it("keeps the first row of a paused reader", () => {
    const { active, result, resize } = setup();
    act(() => result.current.setFollow(false));
    act(() => {
      active.viewportY = 14;
      resize();
    });
    runFrames();
    expect(active.viewportY).toBe(10);
  });

  // Review G3 finding 4.
  it("keeps following when the reader resumes before a queued height restore", () => {
    const { active, result, resize } = setup();
    act(() => result.current.setFollow(false));
    act(() => {
      resize();
      result.current.setFollow(true);
    });
    runFrames();
    expect(active.viewportY).toBe(active.baseY);
    expect(result.current.following).toBe(true);
    // And the next resize has no old place to go back to.
    act(() => resize());
    runFrames();
    expect(active.viewportY).toBe(active.baseY);
  });

  // Task: TASK-0590 AC-02
  it("keeps following when several sizes in a row move the view off the end", () => {
    const { active, result, resize, drift, write } = setup();
    act(() => result.current.setFollow(true));
    for (const line of [60, 35, 80]) {
      act(() => {
        resize();
        drift(line);
      });
      expect(result.current.following).toBe(true);
      // A line that comes in between is no unread one.
      act(() => write("still followed"));
      expect(result.current.following).toBe(true);
      expect(result.current.newLines).toBe(0);
    }
    runFrames();
    expect(active.viewportY).toBe(active.baseY);
    // xterm moves it once more, some frames later.
    act(() => drift(70));
    for (let frame = 0; frame < 10; frame += 1) runFrames();
    expect(active.viewportY).toBe(active.baseY);
    expect(result.current.following).toBe(true);
    expect(frames.size).toBe(0);
  });

  // Task: TASK-0590 AC-02
  it("reaches the end when xterm believes to be there already", () => {
    const { active, own, result, region, resize, drift } = setup();
    act(() => result.current.setFollow(true));
    act(() => {
      resize();
      drift(95);
      own.atEnd = true;
    });
    for (let frame = 0; frame < 10; frame += 1) runFrames();
    expect(active.viewportY).toBe(active.baseY);
    // The button that leads a reader to the end needs the same.
    act(() => {
      region.dispatchEvent(new Event("wheel"));
      drift(95);
      own.atEnd = true;
    });
    expect(result.current.following).toBe(false);
    act(() => result.current.setFollow(true));
    expect(active.viewportY).toBe(active.baseY);
    expect(result.current.following).toBe(true);
  });

  // Task: TASK-0590 AC-02
  it("keeps following when xterm moves the view long after a new size", () => {
    const { active, result, resize, drift, write } = setup();
    act(() => result.current.setFollow(true));
    act(() => resize());
    for (let frame = 0; frame < 10; frame += 1) runFrames();
    expect(frames.size).toBe(0);
    for (const line of [70, 40]) {
      act(() => drift(line));
      act(() => write("still followed"));
      expect(result.current.newLines).toBe(0);
      for (let frame = 0; frame < 10; frame += 1) runFrames();
      expect(active.viewportY).toBe(active.baseY);
      expect(result.current.following).toBe(true);
      expect(frames.size).toBe(0);
    }
  });

  // Task: TASK-0590 AC-02
  it("offers the button when the view cannot be led back", () => {
    const { active, result, drift } = setup();
    act(() => result.current.setFollow(true));
    act(() => drift(70));
    for (let frame = 0; frame < 150; frame += 1) {
      act(() => {
        active.viewportY = 70;
      });
      runFrames();
    }
    active.viewportY = 70;
    runFrames();
    expect(frames.size).toBe(0);
    expect(result.current.following).toBe(false);
  });

  // Task: TASK-0590 AC-02
  it.each(["wheel", "pointerdown", "touchstart", "keydown"])(
    "leaves the view to the reader after a new size (%s)",
    (name) => {
      const { active, result, region, resize, drift } = setup();
      act(() => result.current.setFollow(true));
      act(() => {
        resize();
        region.dispatchEvent(new Event(name));
        drift(40);
      });
      runFrames();
      expect(active.viewportY).toBe(40);
      expect(result.current.following).toBe(false);
    },
  );

  // Task: TASK-0590 AC-02
  it("does not lead a paused reader back to the end", () => {
    const { active, result, resize, drift } = setup();
    act(() => result.current.setFollow(true));
    act(() => {
      resize();
      result.current.setFollow(false);
      drift(90);
    });
    runFrames();
    expect(active.viewportY).toBe(90);
    expect(result.current.following).toBe(false);
  });
});
