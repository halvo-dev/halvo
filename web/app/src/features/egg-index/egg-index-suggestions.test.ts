import { describe, expect, it } from "vitest";
import { indexUnreachable, pickSuggestions } from "@/features/egg-index/egg-index-suggestions";
import { makeEggIndexSource, makeIndexEgg } from "@/mocks/update-fixtures";

describe("pickSuggestions (TASK-0279 AC-02)", () => {
  const index = [
    makeIndexEgg({ id: "forge", name: "Forge", signed: false }),
    makeIndexEgg({ id: "paper", name: "Paper" }),
    makeIndexEgg({ id: "velocity", name: "Velocity" }),
    makeIndexEgg({ id: "velocity-2", name: "velocity " }),
    makeIndexEgg({ id: "fabric", name: "Fabric" }),
  ];

  // Task: TASK-0279 AC-02
  it("leaves out installed names, puts signed eggs first and names each egg once", () => {
    expect(pickSuggestions(index, [" paper"]).map((egg) => egg.id)).toEqual([
      "velocity",
      "fabric",
      "forge",
    ]);
    expect(pickSuggestions(index, [], 2).map((egg) => egg.id)).toEqual(["paper", "velocity"]);
    expect(
      pickSuggestions(
        index,
        index.map((egg) => egg.name),
      ),
    ).toEqual([]);
  });
});

describe("indexUnreachable (TASK-0279 AC-02)", () => {
  const source = (state: "signed" | "unreachable" | "never_fetched" | "expired", enabled = true) =>
    makeEggIndexSource({
      enabled,
      state: { ...makeEggIndexSource().state, state },
    });

  // Task: TASK-0279 AC-02
  it("is true only when no enabled source can list eggs", () => {
    expect(indexUnreachable([source("unreachable"), source("never_fetched")])).toBe(true);
    expect(indexUnreachable([source("unreachable"), source("expired")])).toBe(false);
    expect(indexUnreachable([source("unreachable"), source("signed", false)])).toBe(true);
    expect(indexUnreachable([source("signed", false)])).toBe(false);
    expect(indexUnreachable([])).toBe(false);
  });
});
