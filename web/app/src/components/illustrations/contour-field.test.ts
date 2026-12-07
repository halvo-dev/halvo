import { describe, expect, it } from "vitest";
import { contourField, INDEX_EVERY, LEVELS, seededRandom } from "./contour-field";

// TASK-0272 AC-01: the backdrop's terrain is generated, deterministic per seed and cheap.
describe("contourField", () => {
  it("draws the same lines for the same seed and other lines for another", () => {
    const a = contourField("signin");
    const again = contourField("signin");
    expect(again).toBe(a); // cached: computed once per page load
    expect(contourField("not-found").map((level) => level.d)).not.toEqual(a.map((l) => l.d));
    // A fresh computation (other seed string, same terrain) is identical too.
    expect(seededRandom("x")()).toBe(seededRandom("x")());
  });

  it("gives several levels of well-formed path data with index contours", () => {
    for (const seed of ["signin", "auth", "setup", "not-found", "error", "maintenance"]) {
      const levels = contourField(seed);
      expect(levels.length).toBeGreaterThanOrEqual(LEVELS - 3);
      for (const { d, level, index } of levels) {
        expect(d).toMatch(/^(M-?\d+ -?\d+(Q-?\d+ -?\d+ -?\d+ -?\d+)+L-?\d+ -?\d+)+$/);
        expect(index).toBe(level % INDEX_EVERY === INDEX_EVERY - 1);
      }
      expect(levels.some((level) => level.index)).toBe(true);
    }
  });

  it("stays small enough to paint cheaply", () => {
    const size = contourField("maintenance").reduce((sum, level) => sum + level.d.length, 0);
    expect(size).toBeLessThan(120_000);
  });
});
