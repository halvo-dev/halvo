import { act, renderHook } from "@testing-library/react";
import type { Terminal } from "@xterm/xterm";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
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
  const terminal = {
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
      this.scrollToLine(active.baseY);
    },
  };
  const { result } = renderHook(() => useConsoleView(() => {}));
  act(() => {
    result.current.onTerminal({ reset() {}, writeLines() {} }, terminal as unknown as Terminal);
    onScroll();
  });
  return { active, result, resize: () => onResize() };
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
});
