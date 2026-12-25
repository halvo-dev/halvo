// Audit WEB-12: a folder may list up to 5000 entries. Selecting one entry must
// not re-render every row (INP). Every row calls useNavigate on each render
// (a hook, so React Compiler cannot cache it); this test counts the calls.
import { screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { makeEntry, makeEntryList } from "@/mocks/fixtures";
import { renderApp, signIn } from "@/test/app";
import { FILES_URL, serveFiles } from "@/test/files";

const navigateHooks = vi.hoisted(() => ({ calls: 0 }));

vi.mock("@tanstack/react-router", async (importOriginal) => {
  const original = await importOriginal<typeof import("@tanstack/react-router")>();
  return {
    ...original,
    useNavigate: ((...args: Parameters<typeof original.useNavigate<never>>) => {
      navigateHooks.calls += 1;
      return original.useNavigate(...args);
    }) as typeof original.useNavigate,
  };
});

const ROWS = 300;

describe("file list rendering (WEB-12)", () => {
  // The rows show relative times, so all of them re-render once per minute
  // (lib/format.ts, subscribeMinute). Start 30 s before the next tick, or a
  // tick during the click counts every row (PR #64: 304 calls).
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"], now: new Date("2026-12-01T12:00:30Z") });
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("re-renders only the toggled row when one entry is selected", async () => {
    signIn();
    serveFiles({
      listings: {
        ".": makeEntryList({
          entries: Array.from({ length: ROWS }, (_, index) =>
            makeEntry({ name: `f${String(index).padStart(4, "0")}.txt` }),
          ),
        }),
      },
    });
    const { user } = renderApp(`${FILES_URL}?path=.`);
    const box = await screen.findByRole("checkbox", { name: "Select f0150.txt" });
    expect(screen.getAllByRole("row")).toHaveLength(ROWS + 1);

    navigateHooks.calls = 0;
    await user.click(box);
    expect(box).toBeChecked();
    expect(await screen.findByText("1 selected")).toBeInTheDocument();
    // The toggled row and the browser itself; never all rows.
    expect(navigateHooks.calls).toBeLessThan(10);

    navigateHooks.calls = 0;
    await user.click(screen.getByRole("checkbox", { name: "Select f0151.txt" }));
    expect(await screen.findByText("2 selected")).toBeInTheDocument();
    expect(navigateHooks.calls).toBeLessThan(10);
  });
});
