import { act, render, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  FIRST_LIGHT_FRESH_MS,
  FirstLightSweep,
  useFirstLight,
} from "@/components/state-transition";

describe("useFirstLight (TASK-0442)", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  // Task: TASK-0442 AC-01
  it("never lights on the first render, even when the server already runs", () => {
    const { result } = renderHook(() => useFirstLight(true, () => 1));
    expect(result.current).toEqual({ moment: 0, fresh: false, lit: undefined });
  });

  // Task: TASK-0442 AC-01
  it("does not light for a change nobody here asked for", () => {
    const { result, rerender } = renderHook(
      ({ running, armed }: { running: boolean; armed: number | undefined }) =>
        useFirstLight(running, () => armed),
      { initialProps: { running: false, armed: undefined } },
    );
    rerender({ running: true, armed: undefined });
    expect(result.current.moment).toBe(0);
  });

  // Task: TASK-0442 AC-01
  it("lights once for the viewer's start, not again for later changes", () => {
    const { result, rerender } = renderHook(
      ({ running, armed }: { running: boolean; armed: number | undefined }) =>
        useFirstLight(running, () => armed),
      { initialProps: { running: false, armed: 7 as number | undefined } },
    );
    rerender({ running: true, armed: 7 });
    expect(result.current).toEqual({ moment: 1, fresh: true, lit: 7 });
    // Someone else stops and starts it again under the same (old) command.
    rerender({ running: false, armed: 7 });
    rerender({ running: true, armed: 7 });
    expect(result.current.moment).toBe(1);
    expect(result.current.fresh).toBe(false);
    // A new start command of this viewer lights again.
    rerender({ running: false, armed: 8 });
    rerender({ running: true, armed: 8 });
    expect(result.current.moment).toBe(2);
  });

  // Task: TASK-0442 AC-02
  it("says 'just now' for a minute, then hands back to the uptime", () => {
    vi.useFakeTimers();
    const { result, rerender } = renderHook(
      ({ running }: { running: boolean }) => useFirstLight(running, () => 3),
      { initialProps: { running: false } },
    );
    rerender({ running: true });
    expect(result.current.fresh).toBe(true);
    act(() => {
      vi.advanceTimersByTime(FIRST_LIGHT_FRESH_MS - 1);
    });
    expect(result.current.fresh).toBe(true);
    act(() => {
      vi.advanceTimersByTime(1);
    });
    expect(result.current).toEqual({ moment: 1, fresh: false, lit: 3 });
  });
});

describe("FirstLightSweep (TASK-0442)", () => {
  // Task: TASK-0442 AC-01, AC-02, AC-03
  it("draws nothing before a moment and a decorative, motion-only line after", () => {
    const { container, rerender } = render(<FirstLightSweep moment={0} />);
    expect(container.querySelector("[data-first-light]")).toBeNull();
    rerender(<FirstLightSweep moment={1} />);
    const line = container.querySelector("[data-first-light]");
    expect(line).toHaveAttribute("aria-hidden", "true");
    // Reduced motion hides it; it takes no space (absolute, 2 px).
    expect(line).toHaveClass("motion-reduce:hidden", "absolute", "h-0.5");
    expect(line?.querySelector(".first-light-beam")).not.toBeNull();
  });
});
