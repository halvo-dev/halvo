import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { COPY_FEEDBACK_MS, distinctAnnouncement, useCopyFeedback } from "@/lib/copy";

function Probe({ value }: { value: string }) {
  const { state, message, copy } = useCopyFeedback({ copied: "Copied", failed: "Copy failed" });
  return (
    <>
      <button type="button" onClick={() => void copy(value)} data-state={state}>
        Copy
      </button>
      <span role="status">{message}</span>
    </>
  );
}

describe("copy feedback (MWG copy-button)", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  // Task: TASK-0282 AC-03
  it("makes a repeated announcement differ so VoiceOver reads it again", () => {
    const first = distinctAnnouncement("Copied");
    const second = distinctAnnouncement("Copied");
    const third = distinctAnnouncement("Copied");
    expect(second).not.toBe(first);
    expect(third).not.toBe(second);
    expect(second.trim()).toBe("Copied");
  });

  // Task: TASK-0282 AC-03
  it("restarts the clear timer on a repeat click and never disables the button", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    // user-event installs its own clipboard stub in setup(); spy on that one.
    const writeText = vi.spyOn(navigator.clipboard, "writeText");
    render(<Probe value="halvo" />);
    const button = screen.getByRole("button", { name: "Copy" });
    await user.click(button);
    expect(writeText).toHaveBeenCalledWith("halvo");
    expect(screen.getByRole("status")).toHaveTextContent("Copied");
    await act(() => vi.advanceTimersByTimeAsync(COPY_FEEDBACK_MS - 500));
    await user.click(button);
    expect(button).toBeEnabled();
    // The first timer would have cleared the status by now; the restart keeps it.
    await act(() => vi.advanceTimersByTimeAsync(1000));
    expect(screen.getByRole("status")).toHaveTextContent("Copied");
    await act(() => vi.advanceTimersByTimeAsync(COPY_FEEDBACK_MS));
    expect(screen.getByRole("status")).toHaveTextContent("");
  });

  // Task: TASK-0282 AC-03
  it("reports a failed copy", async () => {
    const user = userEvent.setup();
    vi.spyOn(navigator.clipboard, "writeText").mockRejectedValue(new Error("denied"));
    render(<Probe value="halvo" />);
    await user.click(screen.getByRole("button", { name: "Copy" }));
    expect(screen.getByRole("status")).toHaveTextContent("Copy failed");
  });
});
