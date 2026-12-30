// Where the focus goes after an action (WCAG 2.4.3, docs/design/patterns.md
// "Keyboard and focus"). One answer per case, never the page:
//
// - The request runs: the button keeps the focus. It is `aria-disabled` and
//   `aria-busy`, not `disabled`, and its handler returns early while pending.
// - The dialog shows an error and stays open: the same rule, so the focus is
//   still on the button that tries again. `ConfirmDialog` does this itself.
// - The dialog closes and its trigger is still there: back to the trigger. If
//   the trigger is gone or disabled by then, `ConfirmDialog` takes the page's
//   heading.
// - The action removes the trigger's row: `useRemovalFocus`, the next row, else
//   the one before, else the fallbacks (add button, heading).
// - A control goes away or is disabled later, without a dialog (Start turns
//   into Stop, a save bar closes): `useFocusKeeper` on the group.
// - A panel is closed by its own button: `useFocusReturn` in `lib/focus.ts`.
// - "Try again" succeeds and its message goes away: `focusReplacement` in
//   `lib/focus-replacement.ts`, which `RetryButton` calls.
import { type FocusEvent, type RefObject, useId, useLayoutEffect, useRef } from "react";

export type FocusTarget = RefObject<HTMLElement | null>;

function usable(element: HTMLElement | null | undefined): element is HTMLElement {
  return element?.isConnected === true && !element.matches(":disabled");
}

function firstUsable(targets: readonly FocusTarget[]): HTMLElement | null {
  return targets.map((target) => target.current).find(usable) ?? null;
}

function lazyTarget(find: () => HTMLElement | null): FocusTarget {
  return {
    get current() {
      return find();
    },
  };
}

/** A focus target that is looked up only when the focus moves, e.g. as `finalFocus`. */
export function useFocusTarget(find: () => HTMLElement | null): FocusTarget {
  return lazyTarget(find);
}

/**
 * The page's title as the last fallback: it always stays. A page opened
 * directly has not had the focus there yet, so it is made focusable here.
 */
export const pageHeading: FocusTarget = lazyTarget(() => {
  const heading = document.querySelector<HTMLElement>("main h1");
  if (heading?.hasAttribute("tabindex") === false) heading.setAttribute("tabindex", "-1");
  return heading;
});

const DIALOG_SELECTOR = '[role="dialog"], [role="alertdialog"]';

/** Marks the control of one row that takes the focus when a neighbour is removed. */
interface RemovalControlProps {
  "data-removal-list": string;
  "data-removal-row": string;
}

export interface RemovalFocus {
  /** Spread on one control per row, usually the one that opens the confirmation. */
  control: (row: string) => RemovalControlProps;
  /**
   * Call when the panel has confirmed the removal and before the list loads
   * again: the row is still there, so its neighbours are known. Without a row
   * (several are gone at once) the focus goes to the first fallback.
   */
  removed: (row?: string) => void;
  /**
   * The `finalFocus` of the confirmation: after a removal the control of the
   * next row, else of the one before, else the first fallback on the page.
   * After a cancel it is empty and the dialog returns the focus to the control
   * that had it.
   */
  finalFocus: FocusTarget;
}

/**
 * For a list whose rows are removed after a confirmation: the row that opened
 * the dialog is gone when it closes. `fallbacks` are read when the dialog
 * closes, in order of preference: usually the section's add button, then its
 * heading (with `tabIndex={-1}`). The hook belongs to the component that
 * renders the list, not to the row, which may be gone together with its dialog.
 */
export function useRemovalFocus(...fallbacks: readonly FocusTarget[]): RemovalFocus {
  const list = useId();
  /** The neighbours of a removed row, nearest first, until the focus is back on the page. */
  const neighbours = useRef<HTMLElement[] | undefined>(undefined);
  // Only looks: React and the dialog may read `current` any number of times.
  const finalFocus = useFocusTarget(() => {
    const after = neighbours.current;
    return after === undefined ? null : (after.find(usable) ?? firstUsable(fallbacks));
  });
  return {
    control: (row) => ({ "data-removal-list": list, "data-removal-row": row }),
    removed: (row) => {
      const controls = [...document.querySelectorAll<HTMLElement>("[data-removal-list]")].filter(
        (element) => element.dataset.removalList === list,
      );
      const index = controls.findIndex((element) => element.dataset.removalRow === row);
      const after =
        index < 0 ? [] : [...controls.slice(index + 1), ...controls.slice(0, index).reverse()];
      neighbours.current = after;
      // The removal is over once the focus lands outside the closing dialogs
      // (the confirmation, a sudo dialog in front of it).
      const settle = (event: globalThis.FocusEvent) => {
        const dialog =
          event.target instanceof Element ? event.target.closest(DIALOG_SELECTOR) : null;
        if (dialog !== null && !controls.some((control) => dialog.contains(control))) return;
        document.removeEventListener("focusin", settle);
        if (neighbours.current === after) neighbours.current = undefined;
      };
      document.addEventListener("focusin", settle);
    },
    finalFocus,
  };
}

/**
 * The same for a confirmation that a row menu opens and that lives inside the
 * row: after a cancel the focus returns to `trigger`, the menu's button.
 */
export function useRowRemovalFocus(removal: RemovalFocus, trigger: FocusTarget): FocusTarget {
  return useFocusTarget(() => removal.finalFocus.current ?? trigger.current);
}

/**
 * For a group whose focused control can go away or become `disabled` while no
 * dialog is involved. Spread the result on the group's element; when the
 * control that has the focus is lost in a render, the first usable target takes
 * the focus. If none is there yet, a later render tries again. A focus the user
 * moved elsewhere is never taken. Call it in the component that renders the
 * group, so that it renders together with the change.
 */
export function useFocusKeeper(...targets: readonly FocusTarget[]): {
  onFocus: (event: FocusEvent<HTMLElement>) => void;
  onBlur: () => void;
} {
  const held = useRef<HTMLElement | undefined>(undefined);
  useLayoutEffect(() => {
    const lost = held.current;
    if (lost === undefined || usable(lost)) return;
    const active = document.activeElement;
    if (active !== null && active !== document.body && active !== lost) {
      held.current = undefined;
      return;
    }
    firstUsable(targets)?.focus();
  });
  return {
    onFocus: (event) => {
      // React events of a dialog reach the group through its portal: not ours.
      if (event.currentTarget.contains(event.target)) held.current = event.target;
    },
    // React sends no blur for a control it removes, so this is the user leaving.
    onBlur: () => {
      held.current = undefined;
    },
  };
}

/**
 * For a form whose save row sticks to the screen only while something is
 * unsaved (`SaveRow`): after the save the row returns to its place at the end
 * of the form, with the focused button and the confirmation, often below the
 * screen on a phone. This brings it back into view, as far as needed.
 */
export function useSaveRowInView(dirty: boolean): void {
  const before = useRef(dirty);
  useLayoutEffect(() => {
    if (before.current && !dirty) {
      const row = document.activeElement?.closest("[data-save-row]");
      // jsdom has no scrollIntoView.
      if (row && typeof row.scrollIntoView === "function") row.scrollIntoView({ block: "nearest" });
    }
    before.current = dirty;
  }, [dirty]);
}
