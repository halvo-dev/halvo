import { vi } from "vitest";

const METHODS = ["log", "info", "warn", "error", "debug", "trace"] as const;

function argText(arg: unknown): string {
  if (typeof arg === "string") return arg;
  if (arg instanceof Error) return `${arg.name}: ${arg.message}\n${arg.stack ?? ""}`;
  try {
    return JSON.stringify(arg) ?? String(arg);
  } catch {
    return String(arg);
  }
}

/**
 * Spies on every console method (the output still reaches the console), so a
 * test can assert that a secret never shows up in any of them. Call `restore`
 * in a `finally`.
 */
export function spyOnConsole(): { text: () => string; restore: () => void } {
  const spies = METHODS.map((method) => vi.spyOn(console, method));
  return {
    text: () =>
      spies
        .flatMap((spy) => spy.mock.calls)
        .map((call) => call.map(argText).join(" "))
        .join("\n"),
    restore: () => {
      for (const spy of spies) spy.mockRestore();
    },
  };
}
