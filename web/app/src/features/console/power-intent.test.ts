// TASK-0433 (review B1, B2): a noted stop explains exactly one shutdown.
import { describe, expect, it } from "vitest";
import {
  consumeDeliberateStop,
  dropDeliberateStop,
  dropStart,
  INTENT_TTL_MS,
  noteDeliberateStop,
  noteStart,
  peekStart,
  START_TTL_MS,
} from "@/features/console/power-intent";

describe("deliberate stop intent (Task: TASK-0433 AC-03)", () => {
  it("explains one shutdown and is then used up", () => {
    noteDeliberateStop("srv_a", 1_000);
    expect(consumeDeliberateStop("srv_a", 2_000)).toBe(true);
    // A later crash (also right after a restart) is classified on its own.
    expect(consumeDeliberateStop("srv_a", 3_000)).toBe(false);
  });

  it("expires, is per server and is dropped when the command fails", () => {
    noteDeliberateStop("srv_a", 0);
    expect(consumeDeliberateStop("srv_a", INTENT_TTL_MS + 1)).toBe(false);
    noteDeliberateStop("srv_b", 0);
    expect(consumeDeliberateStop("srv_a", 1)).toBe(false);
    dropDeliberateStop("srv_b");
    expect(consumeDeliberateStop("srv_b", 1)).toBe(false);
  });
});

describe("start intent (Task: TASK-0442 AC-01)", () => {
  it("names the viewer's start until it is dropped or expires, per server", () => {
    const id = noteStart("srv_s", 5_000);
    expect(peekStart("srv_s", 6_000)).toBe(id);
    // Peeking does not use it up; the view that lit drops it.
    expect(peekStart("srv_s", 7_000)).toBe(id);
    expect(peekStart("srv_t", 7_000)).toBeUndefined();
    expect(peekStart("srv_s", 5_000 + START_TTL_MS + 1)).toBeUndefined();
    dropStart("srv_s");
    expect(peekStart("srv_s", 6_000)).toBeUndefined();
  });
});

describe("start intent lifetime (Task: TASK-0442 AC-01, review B2)", () => {
  it("lives exactly 60 seconds, separately named from the stop intent", () => {
    expect(START_TTL_MS).toBe(60_000);
    noteStart("srv_ttl", 1_000);
    expect(peekStart("srv_ttl", 61_000)).toBe(1_000);
    expect(peekStart("srv_ttl", 61_001)).toBeUndefined();
    dropStart("srv_ttl");
  });
});
