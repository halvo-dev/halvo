// TASK-0342 AC-05, AC-08: the one usage meter of the app: thresholds, meter
// semantics for assistive technology, and no "NaN" from broken numbers.
import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { USAGE_FULL, USAGE_NEAR, UsageBar, UsageMeter, UsageText, usageLevel } from "@/components/ui/usage-meter";
import { renderWithProviders } from "@/test/render";

describe("usageLevel (Task: TASK-0342 AC-08)", () => {
  it("warns from 90 % and is at the limit from 95 %", () => {
    expect([USAGE_NEAR, USAGE_FULL]).toEqual([90, 95]);
    expect(usageLevel(89.9)).toBe("ok");
    expect(usageLevel(90)).toBe("near");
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
        <UsageMeter term="Arbeitsspeicher" usage={{ value: "7,3 GiB", limit: "/ 8 GiB", share: 91 }} />
      </dl>,
      { locale: "de" },
    );
    expect(screen.getByRole("meter", { name: "Arbeitsspeicher" })).toHaveAttribute(
      "aria-valuetext",
      "7,3 GiB / 8 GiB, nahe am Limit",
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

// Alpenglow: CPU warm, memory blue, disk green; from 90 % the warning wins.
describe("usage metric colours", () => {
  function fill(container: HTMLElement): string {
    return container.querySelector("svg rect:nth-child(2)")?.getAttribute("class") ?? "";
  }

  it("paints each metric in its chart colour and stays neutral without one", () => {
    const fills = (["cpu", "memory", "disk", undefined] as const).map((metric) => {
      const { container, unmount } = renderWithProviders(<UsageBar share={40} metric={metric} />);
      const found = fill(container);
      unmount();
      return found;
    });
    expect(fills).toEqual(["fill-chart-1", "fill-chart-2", "fill-chart-3", "fill-foreground/55"]);
  });

  it("warns in colour, with a triangle and in words from 90 %", () => {
    const { container } = renderWithProviders(
      <>
        <UsageBar share={90} metric="memory" />
        <UsageText usage={{ value: "1.8 GiB", limit: "/ 2 GiB", share: 90 }} />
      </>,
    );
    expect(fill(container)).toBe("fill-warning-solid");
    expect(screen.getByText("1.8 GiB").className).toContain("text-warning-foreground");
    expect(screen.getByText("near the limit")).toBeInTheDocument();
    expect(container.querySelectorAll("svg")).toHaveLength(2);
  });
});
