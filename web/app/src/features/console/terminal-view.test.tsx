import { expect, it, vi } from "vitest";
import { TerminalView } from "@/features/console/terminal-view";
import { FakeTerminal } from "@/test/fake-terminal";
import { renderWithProviders } from "@/test/render";

// AC: SPEC-0001 AC-47
it("leaves Tab and Shift+Tab to the browser in the read-only terminal", () => {
  renderWithProviders(<TerminalView label="Console output" onReady={vi.fn()} />);
  const terminal = FakeTerminal.instances.at(-1);
  if (terminal === undefined) throw new Error("terminal was not opened");
  expect(terminal.options.disableStdin).toBe(true);
  const handler = terminal.customKeyEventHandler;
  if (handler === undefined) throw new Error("keyboard navigation handler was not attached");

  for (const type of ["keydown", "keyup"]) {
    for (const shiftKey of [false, true]) {
      const event = new KeyboardEvent(type, { key: "Tab", shiftKey, cancelable: true });
      expect(handler(event)).toBe(false);
      expect(event.defaultPrevented).toBe(false);
    }
  }
  for (const key of ["ArrowUp", "ArrowDown", "Enter", "Escape", "a"]) {
    expect(handler(new KeyboardEvent("keydown", { key }))).toBe(true);
  }
});

// Task: TASK-0640 (r4 finding 23)
it("gives the terminal its spoken texts in the reader's language", () => {
  renderWithProviders(<TerminalView label="Konsole" onReady={vi.fn()} />, { locale: "de" });
  expect(FakeTerminal.strings).toEqual({
    promptLabel: "Konsolenausgabe",
    tooMuchOutput: "Zu viele neue Ausgaben zum Vorlesen. Gehen Sie die Zeilen selbst durch.",
  });
});
