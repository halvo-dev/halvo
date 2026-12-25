import type { AnyRouter } from "@tanstack/react-router";
import { act, render, screen } from "@testing-library/react";
import { useRef, useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  FOCUS_RETURN_FRAMES,
  focusHeadingOnNavigation,
  HEADING_FOCUS_WAIT_MS,
  useDeferredHeadingFocus,
  useFocusReturn,
} from "@/lib/focus";

/** Frames run only when the test says so, 60 per second of the frame clock. */
let frames: FrameRequestCallback[] = [];
let clock = 0;
function runFrames(count = 1) {
  for (let round = 0; round < count; round += 1) {
    clock += 1000 / 60;
    for (const frame of frames.splice(0)) frame(clock);
  }
}

// The panels and lists are plain `<div>`s, not `<section>`s: the rules must not depend on markup.
function Panel({
  onDone,
  hiddenHeading = false,
}: {
  onDone?: () => void;
  hiddenHeading?: boolean;
}) {
  const panel = useRef<HTMLDivElement>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  useDeferredHeadingFocus(heading, panel);
  const title = (
    <h2 ref={heading} tabIndex={-1}>
      Your new secret
    </h2>
  );
  return (
    <div ref={panel}>
      {/* `hiddenHeading`: the panel's own markup hides a wrapper, not a modal. */}
      {hiddenHeading ? <div aria-hidden="true">{title}</div> : title}
      <button type="button" onClick={onDone}>
        I have stored it
      </button>
    </div>
  );
}

function Page({ hiddenHeading = false }: { hiddenHeading?: boolean }) {
  return (
    <>
      <button type="button">Outside</button>
      <button type="button">Elsewhere</button>
      <Panel hiddenHeading={hiddenHeading} />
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

  // TASK-0492: a modal still open hides the page; the focus waits until it closes.
  it.each([
    ["aria-hidden", "aria-hidden", "true"],
    ["inert", "inert", ""],
  ])("waits while the panel lies in %s content behind a modal", (_, name, value) => {
    const { container: page } = render(<Page />);
    page.setAttribute(name, value);
    const heading = screen.getByRole("heading", { name: "Your new secret", hidden: true });
    runFrames(10);
    expect(heading).not.toHaveFocus();
    // The modal closes and returns the focus to its trigger in the same frame.
    page.removeAttribute(name);
    const outside = screen.getByRole("button", { name: "Outside" });
    outside.focus();
    runFrames();
    expect(outside).toHaveFocus();
    runFrames();
    expect(heading).toHaveFocus();
    expect(frames).toHaveLength(0);
  });

  // TASK-0492 review: a modal that stays open past the bound never gets its focus taken later.
  it("gives up after the wait bound while the panel stays hidden", () => {
    const { container: page } = render(<Page />);
    page.setAttribute("inert", "");
    runFrames(7200);
    expect(frames).toHaveLength(0);
    page.removeAttribute("inert");
    const outside = screen.getByRole("button", { name: "Outside" });
    outside.focus();
    runFrames(2);
    expect(outside).toHaveFocus();
  });

  it("still waits for a modal that closes within the bound", () => {
    const { container: page } = render(<Page />);
    page.setAttribute("aria-hidden", "true");
    runFrames(Math.floor((HEADING_FOCUS_WAIT_MS * 60) / 1000) - 5);
    page.removeAttribute("aria-hidden");
    screen.getByRole("button", { name: "Outside" }).focus();
    runFrames(2);
    expect(screen.getByRole("heading", { name: "Your new secret" })).toHaveFocus();
  });

  // TASK-0492 review: the PR #14 rule holds when the hiding ends.
  it("never takes the focus the user moved on after the modal returned it", () => {
    const { container: page } = render(<Page />);
    page.setAttribute("aria-hidden", "true");
    runFrames(3);
    page.removeAttribute("aria-hidden");
    // The closing modal returns the focus to its opener before the first exposed frame.
    screen.getByRole("button", { name: "Outside" }).focus();
    runFrames();
    const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
    elsewhere.focus();
    runFrames(2);
    expect(elsewhere).toHaveFocus();
    expect(frames).toHaveLength(0);
  });

  // TASK-0492 review: only a hiding ancestor outside the panel means a modal is open.
  it("does not wait on hidden content inside the panel", () => {
    render(<Page hiddenHeading />);
    screen.getByRole("button", { name: "Outside" }).focus();
    runFrames();
    expect(screen.getByRole("heading", { name: "Your new secret", hidden: true })).toHaveFocus();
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

describe("focusHeadingOnNavigation", () => {
  type Rendered = { fromLocation: object | undefined; pathChanged: boolean };

  /** The one part of the router the function uses. */
  function fakeRouter() {
    let listener: ((event: Rendered) => void) | undefined;
    const router = {
      subscribe: (_event: string, next: (event: Rendered) => void) => {
        listener = next;
        return () => {
          listener = undefined;
        };
      },
    } as unknown as AnyRouter;
    return { router, render: (event: Rendered) => listener?.(event) };
  }

  it("focuses the heading after each path change and leaves the scroll position to the router", () => {
    render(
      <main>
        <h1>Servers</h1>
      </main>,
    );
    const heading = screen.getByRole("heading", { name: "Servers" });
    const focus = vi.spyOn(heading, "focus");
    const { router, render: rendered } = fakeRouter();
    const stop = focusHeadingOnNavigation(router);

    rendered({ fromLocation: undefined, pathChanged: true });
    rendered({ fromLocation: {}, pathChanged: false });
    expect(focus).not.toHaveBeenCalled();

    rendered({ fromLocation: {}, pathChanged: true });
    expect(heading).toHaveFocus();
    expect(focus).toHaveBeenCalledWith({ preventScroll: true });

    stop();
    rendered({ fromLocation: {}, pathChanged: true });
    expect(focus).toHaveBeenCalledTimes(1);
  });
});
