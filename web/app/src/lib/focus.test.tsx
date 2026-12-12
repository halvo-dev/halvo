import { act, render, screen } from "@testing-library/react";
import { useRef, useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FOCUS_RETURN_FRAMES, useDeferredHeadingFocus, useFocusReturn } from "@/lib/focus";

/** Frames run only when the test says so. */
let frames: FrameRequestCallback[] = [];
function runFrames(count = 1) {
  for (let round = 0; round < count; round += 1) {
    for (const frame of frames.splice(0)) frame(performance.now());
  }
}

// The panels and lists are plain `<div>`s, not `<section>`s: the rules must not depend on markup.
function Panel({ onDone }: { onDone?: () => void }) {
  const panel = useRef<HTMLDivElement>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  useDeferredHeadingFocus(heading, panel);
  return (
    <div ref={panel}>
      <h2 ref={heading} tabIndex={-1}>
        Your new secret
      </h2>
      <button type="button" onClick={onDone}>
        I have stored it
      </button>
    </div>
  );
}

function Page() {
  return (
    <>
      <button type="button">Outside</button>
      <Panel />
    </>
  );
}

/**
 * A list whose panel goes away with its own button. `opener` false: the
 * opener is gone too. `moved`: a later render (the list's answer) moves the
 * opener to another place, so React mounts a new element for it.
 */
function List({ opener, moved = false }: { opener: boolean; moved?: boolean }) {
  const [open, setOpen] = useState(true);
  const openerRef = useRef<HTMLButtonElement>(null);
  const headingRef = useRef<HTMLHeadingElement>(null);
  const returnFocus = useFocusReturn();
  const button = (
    <button type="button" ref={openerRef} onClick={() => setOpen(true)}>
      New secret
    </button>
  );
  return (
    <div>
      <h2 ref={headingRef} tabIndex={-1}>
        Your secrets
      </h2>
      {opener && !open && moved && <header>{button}</header>}
      <button type="button">Remove the old secret</button>
      {opener && !open && !moved && <p>{button}</p>}
      {open && (
        <Panel
          onDone={() => {
            setOpen(false);
            returnFocus(openerRef, headingRef);
          }}
        />
      )}
    </div>
  );
}

describe("useDeferredHeadingFocus and useFocusReturn", () => {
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

  it("returns the focus to the opener after the panel is dismissed", () => {
    render(<List opener />);
    runFrames();
    const done = screen.getByRole("button", { name: "I have stored it" });
    done.focus();
    act(() => done.click());
    expect(document.activeElement).toBe(document.body);
    runFrames();
    expect(screen.getByRole("button", { name: "New secret" })).toHaveFocus();
  });

  it("returns the focus to the heading when the opener is gone", () => {
    render(<List opener={false} />);
    runFrames();
    const done = screen.getByRole("button", { name: "I have stored it" });
    done.focus();
    act(() => done.click());
    runFrames();
    expect(screen.getByRole("heading", { name: "Your secrets" })).toHaveFocus();
  });

  it("never takes the focus the user moved elsewhere before the frame", () => {
    render(<List opener />);
    runFrames();
    const done = screen.getByRole("button", { name: "I have stored it" });
    done.focus();
    act(() => done.click());
    const other = screen.getByRole("button", { name: "Remove the old secret" });
    other.focus();
    runFrames(FOCUS_RETURN_FRAMES);
    expect(other).toHaveFocus();
  });

  it("follows the opener when a later render mounts it in another place", () => {
    const { rerender } = render(<List opener />);
    runFrames();
    const done = screen.getByRole("button", { name: "I have stored it" });
    done.focus();
    act(() => done.click());
    runFrames();
    const first = screen.getByRole("button", { name: "New secret" });
    expect(first).toHaveFocus();
    rerender(<List opener moved />);
    expect(first).not.toBeInTheDocument();
    expect(document.activeElement).toBe(document.body);
    runFrames();
    expect(screen.getByRole("button", { name: "New secret" })).toHaveFocus();
  });

  it("stops watching after a bounded number of frames", () => {
    const { rerender } = render(<List opener />);
    runFrames();
    const done = screen.getByRole("button", { name: "I have stored it" });
    done.focus();
    act(() => done.click());
    runFrames(FOCUS_RETURN_FRAMES);
    expect(frames).toHaveLength(0);
    rerender(<List opener moved />);
    runFrames();
    expect(document.activeElement).toBe(document.body);
  });

  it("drops a pending frame when the panel goes away", () => {
    const { unmount } = render(<Page />);
    const cancel = vi.spyOn(window, "cancelAnimationFrame");
    unmount();
    expect(cancel).toHaveBeenCalledWith(1);
  });
});
