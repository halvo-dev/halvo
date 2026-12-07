// TASK-0342 AC-05, AC-08: the one usage meter of the app: thresholds, meter
// semantics for assistive technology, and no "NaN" from broken numbers.
import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { USAGE_FULL, USAGE_NEAR, UsageMeter, usageLevel } from "@/components/ui/usage-meter";
import { renderWithProviders } from "@/test/render";

describe("usageLevel (Task: TASK-0342 AC-08)", () => {
  it("turns amber from 85 % and red from 95 %", () => {
    expect([USAGE_NEAR, USAGE_FULL]).toEqual([85, 95]);
    expect(usageLevel(84.9)).toBe("ok");
    expect(usageLevel(85)).toBe("near");
    expect(usageLevel(94.9)).toBe("near");
    expect(usageLevel(95)).toBe("full");
    expect(usageLevel(140)).toBe("full");
  });

  it("stays neutral without a share", () => {
    expect(usageLevel(undefined)).toBe("ok");
    expect(usageLevel(Number.NaN)).toBe("ok");
  });
});

describe("UsageMeter (Task: TASK-0342 AC-06)", () => {
  function meter(usage: Parameters<typeof UsageMeter>[0]["usage"]) {
    return renderWithProviders(
      <dl>
        <UsageMeter term="Memory" usage={usage} />
      </dl>,
    );
  }

  it("is a meter named by its term with the value, the range and the reading in words", () => {
    meter({ value: "7.7 GiB", limit: "/ 8 GiB", share: 96.25 });
    const element = screen.getByRole("meter", { name: "Memory" });
    expect(element).toHaveProperty("min", 0);
    expect(element).toHaveProperty("max", 100);
    expect(element).toHaveProperty("value", 96);
    expect(element).toHaveAttribute("aria-valuetext", "7.7 GiB / 8 GiB, at the limit");
  });

  it("says the German reading in German", () => {
    renderWithProviders(
      <dl>
        <UsageMeter term="Arbeitsspeicher" usage={{ value: "7,1 GiB", limit: "/ 8 GiB", share: 88 }} />
      </dl>,
      { locale: "de" },
    );
    expect(screen.getByRole("meter", { name: "Arbeitsspeicher" })).toHaveAttribute(
      "aria-valuetext",
      "7,1 GiB / 8 GiB, nahe am Limit",
    );
  });

  it("is no meter without a limit", () => {
    meter({ value: "5 GiB", limit: "no limit", share: undefined });
    expect(screen.queryByRole("meter")).toBeNull();
    expect(screen.getByText("no limit")).toBeInTheDocument();
  });

  it("draws nothing and says no level for a share that is not a number", () => {
    const { container } = meter({
      value: "5 GiB",
      limit: "/ 8 GiB",
      share: Number.NaN,
      peak: Number.POSITIVE_INFINITY,
    });
    expect(screen.queryByRole("meter")).toBeNull();
    expect(container.textContent).not.toContain("NaN");
    expect(container.textContent).not.toContain("limit,");
    expect(container.querySelector("[data-meter-peak]")).toBeNull();
    expect(container.querySelector("svg rect:nth-child(2)")).toBeNull();
  });
});
