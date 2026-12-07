// TASK-0306: a form side sheet opens with focus in its first field, as the
// dialogs it replaced did; Base UI would pick the header's close button,
// the first tabbable element. Pass it a ref to the SideSheetContent:
//   initialFocus={() => firstSheetField(sheetRef.current)}
const FIELD =
  "[data-slot=side-sheet-body] :is(input, select, textarea):not([disabled], [readonly], [type=hidden])";

export function firstSheetField(sheet: HTMLElement | null): HTMLElement | true {
  return sheet?.querySelector<HTMLElement>(FIELD) ?? true;
}

/**
 * WCAG 2.4.11: a field focused inside the scrolling body is brought fully into
 * view. Browsers reveal only the caret of a textarea, which can leave the rest
 * of it under the sheet's footer. Pass as the SideSheetBody's `onFocus`.
 */
export function revealFocused(event: { target: EventTarget | null }): void {
  // jsdom has no scrollIntoView.
  const target = event.target;
  if (target instanceof HTMLElement && typeof target.scrollIntoView === "function") {
    target.scrollIntoView({ block: "nearest" });
  }
}
