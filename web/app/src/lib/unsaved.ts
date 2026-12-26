import { useLingui } from "@lingui/react/macro";
import { useBlocker } from "@tanstack/react-router";
import { useEffect, useRef, useState } from "react";

/**
 * Asks before leaving a form with unsaved changes: on client-side navigation
 * (a confirm) and on reload or tab close (the browser's own prompt). The same
 * guard as the file editor (SPEC-0003 § 7.6) and the one guard of every form
 * (docs/design/patterns.md "Edit flow").
 *
 * `keepOnSamePage`: a navigation that only changes the search (`?tab=`) does
 * not ask, for an editor whose draft lives above its tabs (the egg editor).
 * `keepWithin`: the same for a page of several paths: a navigation to this path
 * or one below it does not ask (the node page with its ports). A reload or a
 * closed tab always asks.
 * `question`: what is lost, when it is not a change (a secret shown only once).
 */
export function useUnsavedChangesGuard(
  dirty: boolean,
  options?: { keepOnSamePage?: boolean; keepWithin?: string; question?: string },
): void {
  const keepOnSamePage = options?.keepOnSamePage ?? false;
  const keepWithin = options?.keepWithin;
  const question = options?.question;
  const { t } = useLingui();
  const dirtyRef = useRef(dirty);
  useEffect(() => {
    dirtyRef.current = dirty;
  }, [dirty]);
  useBlocker({
    shouldBlockFn: ({ current, next }) => {
      if (!dirtyRef.current) return false;
      if (keepOnSamePage && current.pathname === next.pathname) return false;
      if (keepWithin !== undefined && isWithin(next.pathname, keepWithin)) return false;
      return !window.confirm(question ?? t`Discard your unsaved changes?`);
    },
    enableBeforeUnload: () => dirtyRef.current,
  });
}

/**
 * The same guard for a form that only creates something, or whose fields are
 * uncontrolled: there is no stored state to compare with, so any input counts
 * as a change. Spread the result on the `<form>`; nothing asks while `pending`.
 * The navigation after a success passes `ignoreBlocker: true`: a fast answer
 * can arrive before React has told the guard that the request runs.
 */
export function useEditedFormGuard(pending: boolean): { onChange: () => void } {
  const [edited, setEdited] = useState(false);
  useUnsavedChangesGuard(edited && !pending);
  return { onChange: () => setEdited(true) };
}

/** `path` is `root` or below it, by whole segments: `/nodes/ab` is not within `/nodes/a`. */
function isWithin(path: string, root: string): boolean {
  return path === root || path.startsWith(`${root}/`);
}

/** A navigation the leave guard holds until the person chose (see useLeaveGuard). */
export interface HeldNavigation {
  /** The pathname the person wants to go to. */
  to: string;
  proceed: () => void;
  stay: () => void;
}

/**
 * The one other navigation guard (TASK-0444): holds a client-side navigation
 * while `shouldAsk(from, to)` says so and hands it to the caller's own dialog
 * (a choice with more outcomes than leave or stay). No reload prompt: the
 * caller owns its `beforeunload`.
 */
export function useLeaveGuard(
  shouldAsk: (from: string, to: string) => boolean,
): HeldNavigation | undefined {
  const askRef = useRef(shouldAsk);
  useEffect(() => {
    askRef.current = shouldAsk;
  }, [shouldAsk]);
  const blocker = useBlocker({
    shouldBlockFn: ({ current, next }) => askRef.current(current.pathname, next.pathname),
    enableBeforeUnload: false,
    withResolver: true,
  });
  if (blocker.status !== "blocked") return undefined;
  return { to: blocker.next.pathname, proceed: blocker.proceed, stay: blocker.reset };
}
