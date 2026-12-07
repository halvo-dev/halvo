// SPEC-0014 D20 (TASK-0137): node tags are lowercase [a-z0-9-]{1,32}, at most 16.
import { describe, expect, it } from "vitest";
import { parseTags } from "@/features/nodes/node-remainder";

describe("parseTags", () => {
  it("splits on commas and spaces and drops duplicates", () => {
    expect(parseTags("eu-central, nvme  nvme,,gpu")).toEqual({
      tags: ["eu-central", "nvme", "gpu"],
    });
    expect(parseTags("")).toEqual({ tags: [] });
  });

  it("names the first invalid tag and refuses more than 16", () => {
    expect(parseTags("ok, Bad")).toMatchObject({ problem: "invalid", bad: "Bad" });
    expect(parseTags(`a ${"b".repeat(33)}`)).toMatchObject({ problem: "invalid" });
    const many = Array.from({ length: 17 }, (_, index) => `t${index}`).join(",");
    expect(parseTags(many)).toMatchObject({ problem: "too_many" });
  });
});
