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

describe("CpuProfile", () => {
  it("is decorative and shows a flat horizon without samples", () => {
    const { container } = render(<CpuProfile samples={[]} windowMs={60_000} stale={false} />);
    const svg = container.querySelector("svg");
    expect(svg).toHaveAttribute("aria-hidden", "true");
    expect(svg).toHaveAttribute("data-cpu-profile", "empty");
  });
});
