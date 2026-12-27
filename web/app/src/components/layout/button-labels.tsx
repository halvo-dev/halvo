// TASK-0600: with the button style "Icon only" (`data-button-style` on the
// shell, `labelled-button` in styles.css) a button shows only its icon. Its
// label stays its accessible name; whoever sees the page gets it from here, on
// hover and on keyboard focus. One popup for the whole shell, so no page has
// to do anything, and links that look like buttons behave the same.
import { Tooltip } from "@base-ui/react/tooltip";
import { type RefObject, useEffect, useState } from "react";
import { usePortalContainer } from "@/components/layout/portal-container";

/** The pointer rests this long on a button before its label shows. */
export const LABEL_DELAY_MS = 300;
/** Time to move from the button onto its label without losing it (WCAG 1.4.13). */
const LEAVE_DELAY_MS = 150;

/**
 * The label that `button` does not show: undefined while it is on the page.
 * styles.css alone decides that (it hides the text with `font-size: 0`), so the
 * rule is written once.
 */
function hiddenLabelOf(button: HTMLElement): string | undefined {
  if (window.getComputedStyle(button).fontSize !== "0px") return undefined;
  const named = button.getAttribute("aria-label");
  if (named !== null && named !== "") return named;
  const copy = button.cloneNode(true) as HTMLElement;
  for (const hidden of copy.querySelectorAll("[aria-hidden=true]")) hidden.remove();
  const text = (copy.textContent ?? "").replace(/\s+/g, " ").trim();
  return text === "" ? undefined : text;
}

function closestIn(target: EventTarget | null, selector: string): HTMLElement | null {
  return target instanceof Element ? target.closest<HTMLElement>(selector) : null;
}

/**
 * Shows the hidden label of the button under the pointer or with the keyboard
 * focus. Give it the page's path as `key`: a label never outlives its page.
 */
export function ButtonLabels({ shell }: { shell: RefObject<HTMLElement | null> }) {
  const [shown, setShown] = useState<{ button: HTMLElement; label: string } | undefined>(undefined);
  const container = usePortalContainer();
  useEffect(() => {
    const root = shell.current;
    if (root === null) return;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let current: HTMLElement | undefined;
    const show = (button: HTMLElement | undefined) => {
      clearTimeout(timer);
      const label = button === undefined ? undefined : hiddenLabelOf(button);
      current = label === undefined ? undefined : button;
      setShown(button === undefined || label === undefined ? undefined : { button, label });
    };
    const leave = () => {
      clearTimeout(timer);
      // The focus keeps the label as long as it stays on the button.
      if (current?.matches(":focus-visible") === true) return;
      if (current !== undefined) timer = setTimeout(() => show(undefined), LEAVE_DELAY_MS);
    };
    const pointerOver = (event: PointerEvent) => {
      if (event.pointerType === "touch") return;
      if (closestIn(event.target, "[data-button-label]") !== null) {
        clearTimeout(timer);
        return;
      }
      const button = closestIn(event.target, ".labelled-button");
      if (button === null) {
        leave();
        return;
      }
      clearTimeout(timer);
      if (button !== current) timer = setTimeout(() => show(button), LABEL_DELAY_MS);
    };
    const focusIn = (event: FocusEvent) => {
      const button = closestIn(event.target, ".labelled-button");
      if (button?.matches(":focus-visible") === true) show(button);
    };
    const close = () => show(undefined);
    const keyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") close();
    };
    root.addEventListener("pointerover", pointerOver);
    root.addEventListener("pointerleave", leave);
    root.addEventListener("focusin", focusIn);
    root.addEventListener("focusout", close);
    root.addEventListener("click", close);
    document.addEventListener("keydown", keyDown);
    return () => {
      clearTimeout(timer);
      root.removeEventListener("pointerover", pointerOver);
      root.removeEventListener("pointerleave", leave);
      root.removeEventListener("focusin", focusIn);
      root.removeEventListener("focusout", close);
      root.removeEventListener("click", close);
      document.removeEventListener("keydown", keyDown);
    };
  }, [shell]);
  // Firefox takes a focused button off the page without a `focusout`.
  useEffect(() => {
    const root = shell.current;
    if (root === null || shown === undefined) return;
    const observer = new MutationObserver(() => {
      if (!shown.button.isConnected) setShown(undefined);
    });
    observer.observe(root, { childList: true, subtree: true });
    return () => observer.disconnect();
  }, [shell, shown]);
  if (shown === undefined) return null;
  return (
    <Tooltip.Root open>
      <Tooltip.Portal container={container}>
        <Tooltip.Positioner anchor={shown.button} side="bottom" sideOffset={6} className="z-50">
          {/* The button already has this name: read once, not twice. The look of InfoPopover. */}
          <Tooltip.Popup
            aria-hidden="true"
            data-button-label=""
            className="w-max max-w-[min(20rem,calc(100vw-2rem))] rounded-md border border-border-strong bg-popover px-2.5 py-1.5 text-sm break-words text-popover-foreground shadow-md"
          >
            {shown.label}
          </Tooltip.Popup>
        </Tooltip.Positioner>
      </Tooltip.Portal>
    </Tooltip.Root>
  );
}
