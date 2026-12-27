/**
 * MWG `ime-safe-enter-submit`: the Enter that confirms an IME composition
 * (Japanese, Chinese, Korean input) must not trigger an Enter shortcut.
 * `isComposing` covers Chromium and Firefox; Safari delivers that keydown
 * after `compositionend`, so `keyCode` 229 (VK_PROCESSKEY) catches it there.
 */
export function isImeComposing(event: { isComposing: boolean; keyCode: number }): boolean {
  return event.isComposing || event.keyCode === 229;
}

/**
 * For a search or filter field inside a form: Enter there means "search", and
 * the results already follow the typing, so it must not send the whole form.
 */
export function keepEnterFromSubmitting(event: { key: string; preventDefault: () => void }): void {
  if (event.key === "Enter") event.preventDefault();
}

/**
 * TASK-0443: Ctrl+K or ⌘K opens the Wegweiser palette, on every platform (a
 * Mac keyboard and a PC keyboard on the same machine both work). Shift or Alt
 * make it another shortcut; an IME composition never triggers it.
 */
export function isPaletteShortcut(event: {
  key: string;
  ctrlKey: boolean;
  metaKey: boolean;
  altKey: boolean;
  shiftKey: boolean;
  isComposing: boolean;
  keyCode: number;
}): boolean {
  if (isImeComposing(event) || event.altKey || event.shiftKey) return false;
  if (event.ctrlKey === event.metaKey) return false;
  return event.key.toLowerCase() === "k";
}

/** Whether the platform names the modifier ⌘ (macOS, iPadOS, iOS). */
export function isApplePlatform(platform: string): boolean {
  return /mac|iphone|ipad|ipod/i.test(platform);
}

/**
 * TASK-0443 (review B2): whether a global shortcut must leave this key event to
 * the surface it came from: a handler already took it (`defaultPrevented`), or
 * the target or an ancestor, across shadow roots (the CodeMirror editor), is
 * marked `data-shortcuts="local"` (the console command field, the file
 * editors) or is a rich editing surface (`contenteditable`). Ordinary
 * single-line form fields do not count: Ctrl/⌘ K may open the palette there.
 */
export function shortcutIsLocal(event: Pick<Event, "defaultPrevented" | "composedPath">): boolean {
  if (event.defaultPrevented) return true;
  return event
    .composedPath()
    .some(
      (node) =>
        node instanceof HTMLElement &&
        (node.dataset.shortcuts === "local" || node.isContentEditable),
    );
}

/**
 * TASK-0676: where a key moves the focus in a row of controls (a tab list, a
 * toolbar), or undefined for any other key. The arrows follow the eye: in a
 * right-to-left row the next control stands at the left. Wraps at the ends.
 */
export function rowTarget(
  key: string,
  index: number,
  count: number,
  direction: "ltr" | "rtl",
): number | undefined {
  switch (key) {
    case direction === "rtl" ? "ArrowLeft" : "ArrowRight":
      return (index + 1) % count;
    case direction === "rtl" ? "ArrowRight" : "ArrowLeft":
      return (index - 1 + count) % count;
    case "Home":
      return 0;
    case "End":
      return count - 1;
    default:
      return undefined;
  }
}
