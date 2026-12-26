// Alpenglow: the area look of the history chart keeps its text access, its
// keyboard cursor and the gaps for missing samples.
import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { clockFormat } from "@/components/charts/chart-model";
import { tickStep, UsageHistoryChart } from "@/components/charts/usage-history-chart";
import { renderWithProviders } from "@/test/render";

const MINUTE = 60_000;
/** Minutes 0–3 and 6–9 of ten: two runs with a gap between them. */
const cpu = [0, 1, 2, 3, 6, 7, 8, 9].map((minute) => ({ at: minute * MINUTE, value: minute * 10 }));
const memory = cpu.map((point) => ({ ...point, value: 50 }));

function chart(large: boolean) {
  return renderWithProviders(
    <UsageHistoryChart
      series={[
        { key: "cpu", label: "CPU", points: cpu, metric: "cpu" },
        { key: "memory", label: "Memory", points: memory, metric: "memory" },
      ]}
      from={0}
      to={10 * MINUTE}
      intervalMs={MINUTE}
      limit={100}
      format={(value) => `${value}%`}
      label="CPU and memory, last 10 minutes"
      large={large}
    />,
  );
}

describe("UsageHistoryChart", () => {
  it("fills each run on its own, so a gap stays empty", () => {
    const { container } = chart(false);
    expect(container.querySelectorAll('polygon[data-area="cpu"]')).toHaveLength(2);
    expect(container.querySelectorAll('polyline[data-series="cpu"]')).toHaveLength(2);
    expect(container.querySelectorAll("[data-history-gap]")).toHaveLength(1);
    expect(screen.getByText("Shaded: no samples for 2 min.")).toBeInTheDocument();
  });

  it("paints a series in its metric's colour and points each fill at an existing gradient", () => {
    const { container } = chart(false);
    expect(
      container.querySelector('polyline[data-series="memory"]')?.getAttribute("class"),
    ).toContain("stroke-chart-2");
    for (const area of container.querySelectorAll("polygon")) {
      const id = /^url\(#(.+)\)$/.exec(area.getAttribute("fill") ?? "")?.[1];
      expect(id).toBeDefined();
      expect(document.getElementById(id ?? "")?.tagName).toBe("linearGradient");
    }
  });

  it("names the axis and the times in the large plot only, hidden from assistive technology", () => {
    const small = chart(false);
    expect(small.container.querySelector("[data-history-axis]")).toBeNull();
    small.unmount();
    const { container } = chart(true);
    const axis = container.querySelector("[data-history-axis]");
    expect(axis).toHaveAttribute("aria-hidden", "true");
    expect([...(axis?.children ?? [])].map((item) => item.textContent)).toEqual([
      "100%",
      "75%",
      "50%",
      "25%",
      "0%",
    ]);
    expect(container.querySelectorAll("[data-history-times] text")).toHaveLength(7);
  });

  it("moves the readout and the dots with the arrow keys", async () => {
    const user = userEvent.setup();
    const { container } = chart(true);
    const readout = container.querySelector("[data-history-readout]");
    expect(readout).toHaveTextContent("90%");
    screen.getByRole("img", { name: "CPU and memory, last 10 minutes" }).focus();
    await user.keyboard("{Home}");
    expect(readout).toHaveTextContent("0%");
    const dots = [...container.querySelectorAll("[data-series-dot]")];
    expect(dots.map((dot) => dot.getAttribute("x1"))).toEqual(["0", "0"]);
    await user.keyboard("{Escape}");
    expect(readout).toHaveTextContent("90%");
  });

  it("leaves out times by their measured width and keeps the first and the last", () => {
    const widths = [48, 48, 48, 48, 48, 48, 22];
    expect(tickStep(600, widths)).toBe(1);
    expect(tickStep(330, widths)).toBe(2);
    expect(tickStep(180, widths)).toBe(3);
    expect(tickStep(150, widths)).toBe(6);
  });

  it("writes 12-hour times without a leading zero, 24-hour times with one", () => {
    const at = Date.UTC(2026, 11, 25, 9, 22);
    expect(clockFormat("en", "UTC").format(at)).toMatch(/^9:22\sAM$/);
    expect(clockFormat("de", "UTC").format(at)).toBe("09:22");
  });

  it("announces the readout only while the reader moves through the chart", async () => {
    const user = userEvent.setup();
    const { container } = chart(true);
    const readout = container.querySelector("[data-history-readout]");
    expect(readout).toHaveAttribute("aria-live", "off");
    await user.tab();
    await user.keyboard("{ArrowLeft}");
    expect(readout).toHaveAttribute("aria-live", "polite");
    await user.tab();
    expect(readout).toHaveAttribute("aria-live", "off");
  });

  it('says "now" to screen readers only and shows the time while a cursor is active', async () => {
    const user = userEvent.setup();
    const { container } = chart(true);
    const time = () => container.querySelector("[data-history-readout] time");
    expect(time()).toHaveTextContent("now");
    expect(time()).toHaveClass("sr-only");
    screen.getByRole("img", { name: "CPU and memory, last 10 minutes" }).focus();
    await user.keyboard("{Home}");
    expect(time()).not.toHaveClass("sr-only");
  });
});
