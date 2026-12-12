import { render, screen } from "@testing-library/react";
import { useRef } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useDeferredHeadingFocus } from "@/lib/focus";

/** Frames run only when the test says so. */
let frames: FrameRequestCallback[] = [];
function runFrames() {
  for (const frame of frames.splice(0)) frame(performance.now());
}

function Panel({ when }: { when?: boolean | number | undefined }) {
  const heading = useRef<HTMLHeadingElement>(null);
  useDeferredHeadingFocus(heading, when);
  return (
    <section aria-labelledby="panel-heading">
      <h2 id="panel-heading" ref={heading} tabIndex={-1}>
        Your new secret
      </h2>
      <button type="button">I have stored it</button>
    </section>
  );
}

function Page({ when }: { when?: boolean | number | undefined }) {
  return (
    <>
      <button type="button">Outside</button>
      <Panel when={when} />
    </>
  );
}

describe("useDeferredHeadingFocus", () => {
  beforeEach(() => {
    frames = [];
    vi.spyOn(window, "requestAnimationFrame").mockImplementation((frame) => {
      frames.push(frame);
      return frames.length;
    });
  });
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("focuses the heading in the next frame, after a focus return outside the panel", () => {
    render(<Page />);
    const heading = screen.getByRole("heading", { name: "Your new secret" });
    expect(heading).not.toHaveFocus();
    // A closing dialog returns the focus to its trigger outside the panel.
    screen.getByRole("button", { name: "Outside" }).focus();
    runFrames();
    expect(heading).toHaveFocus();
  });

  it("leaves the focus on a control in the panel focused before the frame", () => {
    render(<Page />);
    const done = screen.getByRole("button", { name: "I have stored it" });
    done.focus();
    runFrames();
    expect(done).toHaveFocus();
  });

  it("skips on false and focuses again each time the trigger changes", () => {
    const { rerender } = render(<Page when={0} />);
    const heading = screen.getByRole("heading", { name: "Your new secret" });
    const outside = screen.getByRole("button", { name: "Outside" });
    outside.focus();
    runFrames();
    expect(outside).toHaveFocus();
    rerender(<Page when={1} />);
    runFrames();
    expect(heading).toHaveFocus();
    outside.focus();
    rerender(<Page when={2} />);
    runFrames();
    expect(heading).toHaveFocus();
  });

  it("drops a pending frame when the panel goes away", () => {
    const { unmount } = render(<Page />);
    const cancel = vi.spyOn(window, "cancelAnimationFrame");
    unmount();
    expect(cancel).toHaveBeenCalledWith(1);
  });
});
