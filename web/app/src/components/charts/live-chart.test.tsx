// SPEC-0014 D22 (TASK-0137): every chart has a text alternative; the picture is decorative.
import { act, screen } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it } from "vitest";
import { LiveChart } from "@/components/charts/live-chart";
import { renderWithProviders } from "@/test/render";

/** A chart whose samples grow by one through `push` (rv0137 L7). */
function GrowingChart({ onReady }: { onReady: (push: () => void) => void }) {
  const [points, setPoints] = useState([
    { at: 0, value: 1 },
    { at: 10_000, value: 2 },
  ]);
  onReady(() => setPoints((previous) => [...previous, { at: 20_000, value: 3 }]));
  return (
    <LiveChart
      id="cpu"
      title="CPU"
      series={[{ key: "cpu", label: "CPU", points }]}
      end={points[points.length - 1]?.at ?? 0}
      windowMs={600_000}
      format={String}
    />
  );
}

describe("LiveChart", () => {
  // AC: SPEC-0014 AC-10
  it("shows now, min and max per series and hides the SVG from assistive technology", () => {
    const { container } = renderWithProviders(
      <LiveChart
        id="network"
        title="Network"
        series={[
          {
            key: "rx",
            label: "Received",
            points: [
              { at: 0, value: 10 },
              { at: 10_000, value: 30 },
            ],
          },
          { key: "tx", label: "Sent", points: [{ at: 10_000, value: 5 }] },
          { key: "empty", label: "Nothing", points: [] },
        ]}
        end={10_000}
        windowMs={600_000}
        format={(value) => `${value} B/s`}
      />,
    );
    expect(screen.getByRole("figure", { name: /Network/ })).toBeInTheDocument();
    expect(screen.getByText("Last 10 minutes")).toBeInTheDocument();
    expect(screen.getByText("now 30 B/s, min 10 B/s, max 30 B/s")).toBeInTheDocument();
    expect(screen.getByText("no sample yet")).toBeInTheDocument();
    // The legend uses the same dash as the line (review N4).
    expect(
      container.querySelector("dt svg line[stroke-dasharray]")?.getAttribute("stroke-dasharray"),
    ).toBe("6 4");
    for (const svg of container.querySelectorAll("svg")) {
      expect(svg.getAttribute("aria-hidden")).toBe("true");
    }
    // The second series is dashed, so the lines differ without color.
    expect(
      container.querySelector('polyline[data-series="tx"]')?.getAttribute("stroke-dasharray"),
    ).toBe("6 4");
  });

  it("draws the area under the line and a dot at the newest sample", () => {
    const { container } = renderWithProviders(<GrowingChart onReady={() => {}} />);
    expect(container.querySelector('polygon[data-area="cpu"]')?.getAttribute("points")).toMatch(
      /^[\d.]+,80 .+ [\d.]+,80$/,
    );
    const newest = container
      .querySelector('polyline[data-series="cpu"]')
      ?.getAttribute("points")
      ?.split(" ")
      .at(-1);
    const dot = container.querySelector("[data-series-dot]");
    expect(`${dot?.getAttribute("x1")},${dot?.getAttribute("y1")}`).toBe(newest);
  });

  it("says it waits while no series has a sample", () => {
    renderWithProviders(
      <LiveChart
        id="cpu"
        title="CPU"
        series={[{ key: "cpu", label: "CPU", points: [] }]}
        end={0}
        windowMs={60_000}
        format={String}
      />,
    );
    expect(screen.getByText("Waiting for the first sample…")).toBeInTheDocument();
  });

  // AC: SPEC-0014 AC-10
  it("uses only the window for the text and says when the values are stale (M1, L1)", () => {
    renderWithProviders(
      <LiveChart
        id="cpu"
        title="CPU"
        series={[
          {
            key: "cpu",
            label: "CPU",
            points: [
              { at: 0, value: 999 },
              { at: 3_000_000, value: 5 },
              { at: 3_010_000, value: 7 },
            ],
          },
        ]}
        end={3_010_000}
        windowMs={300_000}
        format={String}
        stale
      />,
    );
    expect(screen.getByText("last 7 (no new samples), min 5, max 7")).toBeInTheDocument();
  });

  it("keeps the line element when a new sample arrives (rv0137 L7: no re-fade)", () => {
    let add = () => {};
    const { container } = renderWithProviders(<GrowingChart onReady={(push) => (add = push)} />);
    const before = container.querySelector('polyline[data-series="cpu"]');
    act(() => add());
    expect(
      container.querySelector('polyline[data-series="cpu"]')?.getAttribute("points"),
    ).toContain("300,");
    expect(container.querySelector('polyline[data-series="cpu"]')).toBe(before);
  });
});
