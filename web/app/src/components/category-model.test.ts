import { describe, expect, it } from "vitest";
import { categoryOf, groupByCategory } from "@/components/category-model";

describe("categoryOf (TASK-0279 AC-01)", () => {
  // Task: TASK-0279 AC-01
  it.each([
    [["minecraft", "paper"], "minecraft"],
    [["Minecraft", "Velocity"], "proxy"],
    [["bungeecord"], "proxy"],
    [["steamcmd", "srcds"], "steam"],
    [["teamspeak"], "voice"],
    [["discord", "nodejs"], "bot"],
    [["MariaDB"], "database"],
  ] as const)("%j is %s", (tags, kind) => {
    expect(categoryOf(tags)).toEqual({ kind, key: kind, tag: "" });
  });

  // Task: TASK-0279 AC-01
  it("keeps an unknown first tag and an egg without tags apart", () => {
    expect(categoryOf(["Valheim", "survival"])).toEqual({
      kind: "other",
      key: "other:valheim",
      tag: "valheim",
    });
    expect(categoryOf([])).toEqual({ kind: "other", key: "other:", tag: "" });
  });

  // Task: TASK-0279 AC-01
  it("ignores inherited object keys as tags", () => {
    expect(categoryOf(["constructor"]).kind).toBe("other");
  });
});

describe("groupByCategory", () => {
  // Task: TASK-0279 AC-01
  it("orders known categories first, then other tags, then untagged items", () => {
    const items = [
      { name: "none", tags: [] },
      { name: "valheim", tags: ["valheim"] },
      { name: "paper", tags: ["minecraft"] },
      { name: "ark", tags: ["ark"] },
      { name: "velocity", tags: ["proxy"] },
      { name: "fabric", tags: ["fabric"] },
    ];
    const groups = groupByCategory(items, (item) => item.tags);
    expect(groups.map((group) => group.category.key)).toEqual([
      "proxy",
      "minecraft",
      "other:ark",
      "other:valheim",
      "other:",
    ]);
    expect(groups[1]?.items.map((item) => item.name)).toEqual(["paper", "fabric"]);
  });
});
