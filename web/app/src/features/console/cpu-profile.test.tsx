import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { CpuProfile, profilePaths } from "@/features/console/cpu-profile";
import type { StatsSample } from "@/features/console/use-console";

// TASK-0272 AC-03: the console header's elevation profile of recent CPU.
const sample = (at: number, permille: number) =>
  ({ at, cpu_usage_permille: permille }) as StatsSample;

describe("profilePaths", () => {
  it("needs two samples in the window", () => {
    expect(profilePaths([], 0, 60_000)).toBeUndefined();
    expect(profilePaths([sample(1000, 500)], 1000, 60_000)).toBeUndefined();
  });

  it("spans the window and scales one core to the top", () => {
    const paths = profilePaths(
      [sample(0, 0), sample(30_000, 1000), sample(60_000, 500)],
      60_000,
      60_000,
    );
    expect(paths?.line).toBe("M0.0 19.0L100.0 2.0L200.0 10.5");
    expect(paths?.area).toBe("M0.0 19.0L100.0 2.0L200.0 10.5L200.0 20L0.0 20Z");
  });

  it("raises the top when a sample uses more than one core", () => {
    const paths = profilePaths([sample(0, 2000), sample(60_000, 1000)], 60_000, 60_000);
    expect(paths?.line).toBe("M0.0 2.0L200.0 10.5");
  });
});

// Task: TASK-0590 AC-01
describe("the ridge with a sample every second", () => {
  const MINUTES = 10 * 60_000;
  const load = (second: number) => (second === 307 ? 950 : 100);
  const seconds = (from: number, to: number) =>
    Array.from({ length: to - from }, (_, index) =>
      sample((from + index) * 1_000, load(from + index)),
    );

  it("stays as short as with fewer samples and keeps the summit", () => {
    const paths = profilePaths(seconds(0, 600), 599_000, MINUTES);
    expect(paths?.line.split("L").length).toBeLessThanOrEqual(121);
    // 95 % of the height: y = 19 - 0.95 * 17, rounded.
    expect(paths?.line.match(/ 2\.9/g)).toHaveLength(1);
  });

  it("does not redraw a summit differently while it moves on", () => {
    const heights = (end: number) =>
      profilePaths(seconds(0, end + 1), end * 1_000, MINUTES)
        ?.line.split("L")
        .map((point) => point.split(" ")[1])
        .filter((y) => y !== "17.3");
    for (const end of [400, 401, 402, 403, 404, 405]) expect(heights(end)).toEqual(["2.9"]);
  });
});

describe("CpuProfile", () => {
  it("is decorative and shows a flat horizon without samples", () => {
    const { container } = render(<CpuProfile samples={[]} windowMs={60_000} stale={false} />);
    const svg = container.querySelector("svg");
    expect(svg).toHaveAttribute("aria-hidden", "true");
    expect(svg).toHaveAttribute("data-cpu-profile", "empty");
  });
});
