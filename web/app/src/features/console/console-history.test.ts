// TASK-0586 (AC-02): the console's command history in local storage, per
// account and server, bounded, removed on sign-out; never a password entry.
import { act, renderHook } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import {
  clearConsoleHistory,
  HISTORY_KEY_PREFIX,
  isPasswordPrompt,
  loadHistory,
  MAX_COMMANDS,
  MAX_SERVERS,
  storeCommand,
  useCommandHistory,
} from "@/features/console/console-history";

const USER = "usr_01jd0000000000000000000001";
const OTHER_USER = "usr_01jd0000000000000000000002";
const SERVER = "srv_01jd0000000000000000000001";
const OTHER_SERVER = "srv_01jd0000000000000000000002";

describe("console history (Task: TASK-0586 AC-02)", () => {
  it("keeps the history per server and per account in local storage", () => {
    storeCommand(USER, SERVER, "say hello");
    storeCommand(USER, SERVER, "list");
    storeCommand(USER, OTHER_SERVER, "stop");
    expect(loadHistory(USER, SERVER)).toEqual(["say hello", "list"]);
    expect(loadHistory(USER, OTHER_SERVER)).toEqual(["stop"]);
    expect(loadHistory(OTHER_USER, SERVER)).toEqual([]);
    expect(window.localStorage.getItem(`${HISTORY_KEY_PREFIX}${USER}`)).toContain("say hello");
  });

  it("does not repeat a command sent twice in a row", () => {
    storeCommand(USER, SERVER, "list");
    storeCommand(USER, SERVER, "list");
    expect(loadHistory(USER, SERVER)).toEqual(["list"]);
  });

  it("is bounded per server and in the number of servers", () => {
    for (let index = 0; index < MAX_COMMANDS + 25; index += 1) {
      storeCommand(USER, SERVER, `say ${index}`);
    }
    const kept = loadHistory(USER, SERVER);
    expect(kept).toHaveLength(MAX_COMMANDS);
    expect(kept.at(-1)).toBe(`say ${MAX_COMMANDS + 24}`);
    expect(kept[0]).toBe("say 25");

    for (let index = 0; index < MAX_SERVERS + 5; index += 1) {
      storeCommand(USER, `srv_${index}`, "list", 1_000 + index);
    }
    const stored = JSON.parse(
      window.localStorage.getItem(`${HISTORY_KEY_PREFIX}${USER}`) ?? "{}",
    ) as Record<string, unknown>;
    expect(Object.keys(stored)).toHaveLength(MAX_SERVERS);
    // The servers used longest ago went first.
    expect(stored.srv_0).toBeUndefined();
    expect(stored[`srv_${MAX_SERVERS + 4}`]).toBeDefined();
  });

  it("reads malformed or tampered storage as empty", () => {
    window.localStorage.setItem(`${HISTORY_KEY_PREFIX}${USER}`, "{not json");
    expect(loadHistory(USER, SERVER)).toEqual([]);
    window.localStorage.setItem(
      `${HISTORY_KEY_PREFIX}${USER}`,
      JSON.stringify({ [SERVER]: { at: 1, commands: ["ok", 42, "x".repeat(5000)] } }),
    );
    expect(loadHistory(USER, SERVER)).toEqual([]);
    window.localStorage.setItem(
      `${HISTORY_KEY_PREFIX}${USER}`,
      JSON.stringify({ [SERVER]: { at: 1, commands: ["ok", "x".repeat(5000)] } }),
    );
    expect(loadHistory(USER, SERVER)).toEqual(["ok"]);
  });

  it("removes every account's history on sign-out and leaves other keys alone", () => {
    storeCommand(USER, SERVER, "list");
    storeCommand(OTHER_USER, SERVER, "stop");
    window.localStorage.setItem("halvo.theme", "dark");
    clearConsoleHistory();
    expect(loadHistory(USER, SERVER)).toEqual([]);
    expect(loadHistory(OTHER_USER, SERVER)).toEqual([]);
    expect(window.localStorage.getItem("halvo.theme")).toBe("dark");
  });

  it("restores the stored history after a reload (a new hook instance)", () => {
    const first = renderHook(() => useCommandHistory(USER, SERVER));
    act(() => first.result.current.remember("whitelist add alex"));
    first.unmount();
    const second = renderHook(() => useCommandHistory(USER, SERVER));
    expect(second.result.current.entries).toEqual(["whitelist add alex"]);
  });

  it("switches to the other server's history", () => {
    storeCommand(USER, OTHER_SERVER, "stop");
    const { result, rerender } = renderHook(({ server }) => useCommandHistory(USER, server), {
      initialProps: { server: SERVER },
    });
    expect(result.current.entries).toEqual([]);
    rerender({ server: OTHER_SERVER });
    expect(result.current.entries).toEqual(["stop"]);
  });

  it("keeps the history in memory only without a signed-in user", () => {
    const { result } = renderHook(() => useCommandHistory(undefined, SERVER));
    act(() => result.current.remember("list"));
    expect(result.current.entries).toEqual(["list"]);
    expect(window.localStorage.length).toBe(0);
  });
});

describe("password prompts (Task: TASK-0586 negative case 2)", () => {
  it("recognises a password prompt as the newest output line", () => {
    expect(isPasswordPrompt("Password:")).toBe(true);
    expect(isPasswordPrompt("Enter password for admin: ")).toBe(true);
    expect(isPasswordPrompt("Passwort:")).toBe(true);
    expect(isPasswordPrompt("Enter passphrase for key:")).toBe(true);
    expect(isPasswordPrompt("[12:00:00 INFO]: Password changed for alex")).toBe(false);
    expect(isPasswordPrompt("[12:00:00 INFO]: Done (3.2s)!")).toBe(false);
  });

  it("never stores a command typed into a password prompt", () => {
    const { result } = renderHook(() => useCommandHistory(USER, SERVER));
    act(() => result.current.remember("hunter2", { secret: true }));
    expect(result.current.entries).toEqual([]);
    expect(loadHistory(USER, SERVER)).toEqual([]);
    expect(JSON.stringify({ ...window.localStorage })).not.toContain("hunter2");
  });
});
