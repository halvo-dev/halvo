// TASK-0588 (AC-02): the draft of the file the editor shows. A file that was
// empty when it opened (what "New file" creates) is new until it is saved; its
// text is kept while the person types. A draft found on opening is offered and
// stays untouched until the person restores or discards it.
import { type RefObject, useCallback, useEffect, useRef, useState } from "react";
import type { EditorHandle } from "@/features/files/code-editor";
import {
  type DraftOutcome,
  type FileDraft,
  loadDraft,
  removeDrafts,
  storeDraft,
} from "@/features/files/file-drafts";

/** The text is kept this long after the last keystroke, and at once when the page goes away. */
export const DRAFT_DELAY_MS = 500;

export function useFileDraft(
  userId: string | undefined,
  serverId: string,
  path: string,
  handle: RefObject<EditorHandle | null>,
) {
  const [offer, setOffer] = useState<FileDraft | undefined>(undefined);
  const offered = useRef(false);
  const [outcome, setOutcome] = useState<DraftOutcome | undefined>(undefined);
  /** The open file has never been saved with content. */
  const isNew = useRef(false);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);

  const stopTimer = useCallback(() => {
    if (timer.current !== undefined) clearTimeout(timer.current);
    timer.current = undefined;
  }, []);

  const keep = useCallback(() => {
    stopTimer();
    if (userId === undefined || handle.current === null) return;
    setOutcome(storeDraft(userId, serverId, path, handle.current.getValue(), Date.now()));
  }, [userId, serverId, path, handle, stopTimer]);

  /** The file was read (its text), or could not be (undefined). */
  const opened = useCallback(
    (text: string | undefined) => {
      stopTimer();
      const now = Date.now();
      let draft = userId === undefined ? undefined : loadDraft(userId, serverId, path, now);
      if (userId !== undefined && draft !== undefined && draft.text === text) {
        // Another tab saved exactly this text: there is nothing left to recover.
        removeDrafts(userId, serverId, path, now);
        draft = undefined;
      }
      isNew.current = text === "";
      offered.current = draft !== undefined;
      setOffer(draft);
      setOutcome(undefined);
    },
    [userId, serverId, path, stopTimer],
  );

  const changed = useCallback(() => {
    if (!isNew.current || offered.current) return;
    stopTimer();
    timer.current = setTimeout(keep, DRAFT_DELAY_MS);
  }, [keep, stopTimer]);

  const remove = useCallback(() => {
    stopTimer();
    if (userId !== undefined) removeDrafts(userId, serverId, path, Date.now());
    setOutcome(undefined);
  }, [userId, serverId, path, stopTimer]);

  /** The person gave up the editor's text (left the page, reloaded the file). */
  const abandoned = useCallback(() => {
    if (!offered.current) remove();
  }, [remove]);

  /** Everything the editor shows is on the node now. */
  const saved = useCallback(() => {
    if (!offered.current) remove();
    isNew.current = false;
  }, [remove]);

  const discard = useCallback(() => {
    offered.current = false;
    setOffer(undefined);
    remove();
  }, [remove]);

  /** The editor shows the draft now; it stays kept until the file is saved. */
  const restored = useCallback(() => {
    offered.current = false;
    isNew.current = true;
    setOffer(undefined);
    setOutcome("stored");
  }, []);

  // A reload, a closed tab or a phone that drops the tab in the background.
  useEffect(() => {
    const flush = () => {
      if (timer.current !== undefined) keep();
    };
    const onVisibility = () => {
      if (document.visibilityState === "hidden") flush();
    };
    window.addEventListener("pagehide", flush);
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      window.removeEventListener("pagehide", flush);
      document.removeEventListener("visibilitychange", onVisibility);
    };
  }, [keep]);
  useEffect(() => stopTimer, [stopTimer]);

  return { offer, outcome, opened, changed, abandoned, saved, discard, restored };
}
