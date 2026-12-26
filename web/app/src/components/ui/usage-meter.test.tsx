// TASK-0342 AC-05, AC-08: the one usage meter of the app: thresholds, meter
// semantics for assistive technology, and no "NaN" from broken numbers.
import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { USAGE_FULL, USAGE_NEAR, UsageBar, UsageMeter, UsageText, usageLevel } from "@/components/ui/usage-meter";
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

  // Task: TASK-0640. An empty track reads as zero, and unknown is not zero.
  it("draws no track without a reading, and one while the first reading loads", () => {
    const unknown = meter(undefined);
    expect(screen.queryByRole("meter")).toBeNull();
    expect(screen.getByText("No data")).toBeInTheDocument();
    expect(unknown.container.querySelector("[data-meter]")).toBeNull();
    unknown.unmount();
    const { container } = renderWithProviders(
      <dl>
        <UsageMeter term="Memory" usage={undefined} loading empty={<span>loading</span>} />
      </dl>,
    );
    expect(container.querySelector("[data-meter=none]")).toBeInTheDocument();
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

// Alpenglow: CPU warm, memory blue, disk green; the warning colours win from 85 %.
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

  it.each([
    [85, "near the limit", "fill-warning-solid", "text-warning-foreground"],
    [95, "at the limit", "fill-danger-solid", "text-destructive"],
  ] as const)("warns at %i %% in colour, with a triangle and in words", (share, words, bar, text) => {
    const { container } = renderWithProviders(
      <>
        <UsageBar share={share} metric="memory" />
        <UsageText usage={{ value: "1.8 GiB", limit: "/ 2 GiB", share }} />
      </>,
    );
    expect(fill(container)).toBe(bar);
    expect(screen.getByText("1.8 GiB").className).toContain(text);
    expect(screen.getByText(words)).toBeInTheDocument();
    expect(container.querySelectorAll("svg")).toHaveLength(2);
  });
});

// Task: TASK-0640. An old reading keeps its sign, but not in the colour of an alarm.
describe("UsageText of an old reading", () => {
  it("draws the warning sign in the quiet text colour", () => {
    const usage = { value: "7.7 GiB", limit: "/ 8 GiB", share: 96.25 };
    const { container } = renderWithProviders(
      <>
        <UsageText usage={usage} />
        <UsageText usage={usage} dim />
      </>,
    );
    const [now, old] = container.querySelectorAll("svg");
    expect(now).not.toHaveClass("text-muted-foreground");
    expect(old).toHaveClass("text-muted-foreground");
    expect(screen.getAllByText("at the limit")).toHaveLength(2);
  });
});
