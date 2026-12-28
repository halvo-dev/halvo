import { describe, expect, it } from "vitest";
import {
  isApplePlatform,
  isImeComposing,
  isPaletteShortcut,
  rowTarget,
  shortcutIsLocal,
} from "@/lib/keyboard";

describe("isImeComposing", () => {
  // Task: TASK-0282 AC-01
  it("treats an Enter that confirms an IME composition as composing", () => {
    expect(isImeComposing(new KeyboardEvent("keydown", { key: "Enter", isComposing: true }))).toBe(
      true,
    );
    // Safari: composition already ended, but the keydown reports VK_PROCESSKEY.
    expect(isImeComposing({ isComposing: false, keyCode: 229 })).toBe(true);
  });

  // Task: TASK-0282 AC-01
  it("lets a plain Enter through", () => {
    expect(isImeComposing({ isComposing: false, keyCode: 13 })).toBe(false);
  });
});

describe("isPaletteShortcut", () => {
  const key = (init: KeyboardEventInit) => new KeyboardEvent("keydown", init);

  // Task: TASK-0443 AC-01
  it("opens on Ctrl+K and on ⌘K", () => {
    expect(isPaletteShortcut(key({ key: "k", ctrlKey: true }))).toBe(true);
    expect(isPaletteShortcut(key({ key: "k", metaKey: true }))).toBe(true);
    // Caps Lock on.
    expect(isPaletteShortcut(key({ key: "K", ctrlKey: true }))).toBe(true);
  });

  // Task: TASK-0443 AC-01
  it("ignores other combinations and IME compositions", () => {
    expect(isPaletteShortcut(key({ key: "k" }))).toBe(false);
    expect(isPaletteShortcut(key({ key: "k", ctrlKey: true, shiftKey: true }))).toBe(false);
    expect(isPaletteShortcut(key({ key: "k", ctrlKey: true, altKey: true }))).toBe(false);
    expect(isPaletteShortcut(key({ key: "k", ctrlKey: true, metaKey: true }))).toBe(false);
    expect(isPaletteShortcut(key({ key: "j", ctrlKey: true }))).toBe(false);
    expect(isPaletteShortcut(key({ key: "k", ctrlKey: true, isComposing: true }))).toBe(false);
  });

  // Task: TASK-0443 AC-01
  it("names ⌘ on Apple platforms only", () => {
    expect(isApplePlatform("MacIntel")).toBe(true);
    expect(isApplePlatform("iPhone")).toBe(true);
    expect(isApplePlatform("Win32")).toBe(false);
    expect(isApplePlatform("Linux x86_64")).toBe(false);
  });
});

describe("shortcutIsLocal", () => {
  /** Whether the window-level listener sees the key as local (`composedPath` is live only during dispatch). */
  function localAt(target: HTMLElement, prevented = false): boolean {
    let local: boolean | undefined;
    const listener = (event: Event) => {
      local = shortcutIsLocal(event);
    };
    window.addEventListener("keydown", listener);
    if (prevented) target.addEventListener("keydown", (e) => e.preventDefault(), { once: true });
    target.dispatchEvent(
      new KeyboardEvent("keydown", {
        key: "k",
        ctrlKey: true,
        bubbles: true,
        composed: true,
        cancelable: true,
      }),
    );
    window.removeEventListener("keydown", listener);
    if (local === undefined) throw new Error("no keydown reached the window");
    return local;
  }

  // Task: TASK-0443 AC-01
  it("keeps marked surfaces, editors in shadow roots and handled keys local", () => {
    const local = document.createElement("div");
    local.dataset.shortcuts = "local";
    const field = document.createElement("input");
    local.append(field);
    // The code editor: CodeMirror lives in an open shadow root of a marked host.
    const host = document.createElement("div");
    host.dataset.shortcuts = "local";
    const content = document.createElement("div");
    host.attachShadow({ mode: "open" }).append(content);
    const plain = document.createElement("input");
    document.body.append(local, host, plain);
    try {
      expect(localAt(field)).toBe(true);
      expect(localAt(content)).toBe(true);
      expect(localAt(plain, true)).toBe(true);
      // An ordinary single-line field is not local: Ctrl/⌘ K may open the palette.
      expect(localAt(plain)).toBe(false);
    } finally {
      local.remove();
      host.remove();
      plain.remove();
    }
  });
});

// Task: TASK-0676 AC-03
describe("rowTarget", () => {
  it.each([
    ["ArrowRight", "ltr", 2],
    ["ArrowLeft", "ltr", 0],
    ["ArrowLeft", "rtl", 2],
    ["ArrowRight", "rtl", 0],
    ["Home", "rtl", 0],
    ["End", "rtl", 3],
    ["a", "rtl", undefined],
  ] as const)("%s in a %s row", (key, direction, target) => {
    expect(rowTarget(key, 1, 4, direction)).toBe(target);
  });

  it("wraps at both ends", () => {
    expect(rowTarget("ArrowLeft", 3, 4, "rtl")).toBe(0);
    expect(rowTarget("ArrowRight", 0, 4, "rtl")).toBe(3);
  });
});
