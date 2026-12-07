import { useEffect, useRef, useState } from "react";

/** How long "Copied" stays before the status line clears. */
export const COPY_FEEDBACK_MS = 3000;

let lastAnnouncement = "";

/**
 * MWG `copy-button`: VoiceOver skips a status message identical to the
 * previous one, even after the region was emptied. A repeat gets a no-break
 * space, which is not read aloud, so a second copy is announced again. One
 * page-wide value is enough; another button's message only alternates too.
 */
export function distinctAnnouncement(message: string): string {
  const next = message === lastAnnouncement ? `${message} ` : message;
  lastAnnouncement = next;
  return next;
}

export type CopyState = "idle" | "copied" | "failed";

/**
 * Copies text and reports it in a status line: the message clears after
 * {@link COPY_FEEDBACK_MS}; a repeat click restarts that time instead of
 * stacking timers, and the button is never disabled meanwhile (MWG `copy-button`).
 */
export function useCopyFeedback(messages: { copied: string; failed: string }): {
  state: CopyState;
  message: string;
  /** Copies `value`; resolves to the outcome. */
  copy: (value: string) => Promise<CopyState>;
} {
  const [feedback, setFeedback] = useState<{ state: CopyState; message: string }>({
    state: "idle",
    message: "",
  });
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);
  async function copy(value: string): Promise<CopyState> {
    clearTimeout(timer.current);
    let state: CopyState = "copied";
    try {
      await navigator.clipboard.writeText(value);
    } catch {
      state = "failed";
    }
    const text = state === "copied" ? messages.copied : messages.failed;
    setFeedback({ state, message: distinctAnnouncement(text) });
    timer.current = setTimeout(() => setFeedback({ state: "idle", message: "" }), COPY_FEEDBACK_MS);
    return state;
  }
  return { ...feedback, copy };
}

/** Selects the text of `element`, so a failed copy can be done by hand. */
export function selectContents(element: Element | null): void {
  const selection = window.getSelection();
  if (element === null || selection === null) return;
  const range = document.createRange();
  range.selectNodeContents(element);
  selection.removeAllRanges();
  selection.addRange(range);
}
