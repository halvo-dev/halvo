// SPEC-0014 D22, D57 (TASK-0137): the ring buffer, rates and text alternative of the live charts.
import { describe, expect, it } from "vitest";
import {
  appendSample,
  CHART_HEIGHT,
  counterRates,
  inWindow,
  niceTop,
  periodMs,
  polylinePoints,
  polylineRuns,
  summarize,
  trimToWindow,
} from "@/components/charts/chart-model";

describe("chart model", () => {
  it("clamps the graph period to 1–60 minutes", () => {
    expect(periodMs(0)).toBe(60_000);
    expect(periodMs(5)).toBe(300_000);
    expect(periodMs(600)).toBe(3_600_000);
    expect(periodMs(Number.NaN)).toBe(600_000);
  });

  it("keeps only the window and ignores resent samples", () => {
    let buffer: { at: number }[] = [];
    for (const at of [0, 10_000, 20_000, 30_000]) buffer = appendSample(buffer, { at }, 20_000);
    expect(buffer.map((item) => item.at)).toEqual([10_000, 20_000, 30_000]);
    // A reconnect may resend the last sample: nothing changes.
    expect(appendSample(buffer, { at: 30_000 }, 20_000)).toBe(buffer);
    expect(trimToWindow(buffer, 10_000).map((item) => item.at)).toEqual([20_000, 30_000]);
    expect(trimToWindow([], 10_000)).toEqual([]);
  });

  it("derives rates from cumulative counters and skips a counter reset", () => {
    const rates = counterRates([
      { at: 0, value: 1000 },
      { at: 10_000, value: 6000 },
      { at: 20_000, value: 100 },
      { at: 30_000, value: 1100 },
    ]);
    expect(rates).toEqual([
      { at: 10_000, value: 500 },
      // The run after the reset does not join the one before it (review L1).
      { at: 30_000, value: 100, gapBefore: true },
    ]);
  });

  it("summarizes now, min and max", () => {
    expect(summarize([])).toBeUndefined();
    expect(
      summarize([
        { at: 1, value: 4 },
        { at: 2, value: 1 },
        { at: 3, value: 3 },
      ]),
    ).toEqual({ current: 3, min: 1, max: 4 });
  });

  it("maps points into the viewBox and clips values above the top", () => {
    const points = polylinePoints(
      [
        { at: 0, value: 0 },
        { at: 50, value: 50 },
        { at: 100, value: 500 },
        { at: -10, value: 1 },
      ],
      100,
      100,
      100,
    );
    expect(points).toBe(`0,${CHART_HEIGHT} 150,40 300,0`);
  });

  it("rounds the axis top to 1, 2 or 5 × 10^n", () => {
    expect(niceTop(0)).toBe(1);
    expect(niceTop(130)).toBe(200);
    expect(niceTop(420)).toBe(500);
    expect(niceTop(1000)).toBe(1000);
    expect(niceTop(7)).toBe(10);
  });

  it("keeps only the graph period's points (review M1)", () => {
    const points = [
      { at: 0, value: 900 },
      { at: 50_000, value: 1 },
      { at: 60_000, value: 2 },
    ];
    expect(inWindow(points, 60_000, 20_000)).toEqual([
      { at: 50_000, value: 1 },
      { at: 60_000, value: 2 },
    ]);
  });

  it("breaks the line at gaps and counter resets (review L1)", () => {
    const runs = polylineRuns(
      [
        { at: 0, value: 1 },
        { at: 10_000, value: 1 },
        { at: 50_000, value: 1 },
        { at: 60_000, value: 1, gapBefore: true },
        { at: 70_000, value: 1 },
      ],
      70_000,
      70_000,
      2,
    );
    expect(runs.map((run) => run.split(" ").length)).toEqual([2, 1, 2]);
  });
});
