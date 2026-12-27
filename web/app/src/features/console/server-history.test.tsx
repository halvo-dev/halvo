// TASK-0342 AC-07: the usage history under the live meters: stored minutes and
// live samples in one line, gaps kept as gaps, the switches, the account's
// time zone, the limit, and the loading, empty and error states.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { HttpResponse, http } from "msw";
import { afterEach, describe, expect, it } from "vitest";
import {
  type HistoryChartSeries,
  missingIntervals,
  UsageHistoryChart,
} from "@/components/charts/usage-history-chart";
import { historySeries, type ResourceHistory } from "@/features/console/resource-history";
import { ServerMeters } from "@/features/console/server-charts";
import { ServerUsageHistory } from "@/features/console/server-history";
import type { StatsSample } from "@/features/console/use-console";
import { setDisplayTimeZone } from "@/lib/format";
import { server } from "@/test/msw";
import { renderWithProviders } from "@/test/render";

const MINUTE = 60_000;
/** `to` of the window: the start of the next minute (TASK-0343). */
const TO = Date.parse("2026-12-03T12:00:00Z");
const FROM = TO - 60 * MINUTE;
const PATH = "*/api/client/servers/:server_id/resources/history";

/** The 60 minutes of [FROM, TO) without the ten minutes 20..29 ago. */
function history(limits?: Partial<ResourceHistory["limits"]>): ResourceHistory {
  const points = Array.from({ length: 60 }, (_, index) => 60 - index)
    .filter((ago) => ago < 20 || ago > 29)
    .map((ago) => ({
      t: new Date(TO - ago * MINUTE).toISOString(),
      cpu_percent: ago === 5 ? 380 : 100,
      memory_bytes: 1_000,
      disk_bytes: null,
      rx_bytes_per_s: 10,
      tx_bytes_per_s: 5,
    }));
  return {
    interval_seconds: 60,
    from: new Date(FROM).toISOString(),
    to: new Date(TO).toISOString(),
    points,
    limits: { cpu_percent: 400, memory_bytes: null, disk_bytes: null, ...limits },
  };
}

function live(at: number, counter: number, cpuPermille = 1_500): StatsSample {
  return {
    at,
    sampled_at: new Date(at).toISOString(),
    cpu_usage_permille: cpuPermille,
    memory_current_bytes: 1_100,
    memory_max_bytes: 0,
    network_rx_bytes: counter,
    network_tx_bytes: counter,
    disk_used_bytes: 2_000,
    disk_state: "ok",
  };
}

function cpuSeries(points: HistoryChartSeries["points"]): HistoryChartSeries[] {
  return [{ key: "cpu", label: "CPU", points }];
}

const storedCpu = history().points.map((point) => ({
  at: Date.parse(point.t),
  value: point.cpu_percent,
}));

afterEach(() => setDisplayTimeZone(undefined));

describe("historySeries (Task: TASK-0342 AC-07)", () => {
  it("appends only the live samples after the newest stored minute", () => {
    const [cpu] = historySeries(history(), [live(TO - 90_000, 0), live(TO + 10_000, 0)], "cpu");
    expect(cpu?.at(-1)).toMatchObject({ at: TO + 10_000, value: 150 });
    expect(cpu?.filter((point) => point.at > TO - MINUTE)).toHaveLength(1);
  });

  it("starts a new baseline after a counter reset and reads the next rate normally", () => {
    const [rx] = historySeries(
      undefined,
      [live(0, 1_000), live(10_000, 11_000), live(20_000, 500), live(30_000, 2_500)],
      "network",
    );
    // 1 000 B/s, nothing across the reset, then 200 B/s from the new baseline.
    expect(rx).toEqual([
      { at: 10_000, value: 1_000, breakBefore: false },
      { at: 30_000, value: 200, breakBefore: true },
    ]);
  });

  it("drops the baseline after a reconnect gap of more than 90 s and breaks the line", () => {
    const [rx] = historySeries(
      undefined,
      [live(0, 0), live(10_000, 10_000), live(130_000, 1_000_000), live(140_000, 1_010_000)],
      "network",
    );
    // No 8 250 B/s average over the two minutes without samples.
    expect(rx).toEqual([
      { at: 10_000, value: 1_000, breakBefore: false },
      { at: 140_000, value: 1_000, breakBefore: true },
    ]);
    const [cpu] = historySeries(undefined, [live(0, 0), live(130_000, 0)], "cpu");
    expect(cpu?.map((point) => point.breakBefore)).toEqual([false, true]);
  });

  // Task: TASK-0590 AC-01
  it("draws a point every 10 s from a sample every second, without a second's spike", () => {
    // 1 000 B every second and 50 000 B more in second 17.
    const seconds = Array.from({ length: 31 }, (_, second) =>
      live(second * 1_000, second * 1_000 + (second >= 17 ? 50_000 : 0)),
    );
    const [rx] = historySeries(undefined, seconds, "network");
    expect(rx?.map(({ at, value }) => [at, value])).toEqual([
      [10_000, 1_000],
      [20_000, 6_000],
      [30_000, 1_000],
    ]);
    const [cpu] = historySeries(undefined, seconds, "cpu");
    expect(cpu?.map(({ at }) => at)).toEqual([0, 10_000, 20_000, 30_000]);
  });

  // Task: TASK-0590 AC-01
  it("sees a restart between two of its points", () => {
    // Up to 14 000 B, a restart in second 15, then 30 000 B a second: more than before.
    const seconds = Array.from({ length: 21 }, (_, second) =>
      live(second * 1_000, second < 15 ? second * 1_000 : (second - 15) * 30_000),
    );
    const [rx] = historySeries(undefined, seconds, "network");
    expect(rx?.map(({ value }) => value)).toEqual([1_000, 1_000]);
    const more = [
      ...seconds,
      ...[21, 22, 23, 24, 25].map((s) => live(s * 1_000, (s - 15) * 30_000)),
    ];
    const [later] = historySeries(undefined, more, "network");
    expect(later?.at(-1)).toEqual({ at: 25_000, value: 30_000, breakBefore: true });
  });
});

describe("missingIntervals (Task: TASK-0342 AC-07)", () => {
  it("counts the missing minutes of [from, to), not the minutes around them", () => {
    const points = [0, 2].map((minute) => ({ at: minute * MINUTE }));
    expect(missingIntervals(points, 0, 3 * MINUTE, MINUTE)).toEqual({
      spans: [{ from: MINUTE, to: 2 * MINUTE }],
      count: 1,
    });
  });

  it("includes leading and trailing missing minutes", () => {
    const points = [{ at: 2 * MINUTE + 5_000 }];
    expect(missingIntervals(points, 0, 5 * MINUTE, MINUTE)).toEqual({
      spans: [
        { from: 0, to: 2 * MINUTE },
        { from: 3 * MINUTE, to: 5 * MINUTE },
      ],
      count: 4,
    });
  });
});

describe("UsageHistoryChart (Task: TASK-0342 AC-07)", () => {
  function chart(props: Partial<Parameters<typeof UsageHistoryChart>[0]> = {}) {
    return renderWithProviders(
      <UsageHistoryChart
        series={cpuSeries(storedCpu)}
        from={FROM}
        to={TO}
        intervalMs={MINUTE}
        limit={400}
        format={(value) => `${value} %`}
        label="CPU, last hour"
        {...props}
      />,
    );
  }

  it("breaks the line at a gap, shades it and counts the missing minutes", () => {
    const { container } = chart();
    expect(container.querySelectorAll('polyline[data-series="cpu"]')).toHaveLength(2);
    expect(container.querySelectorAll("[data-history-gap]")).toHaveLength(1);
    expect(container.querySelector("[data-history-gaps]")?.textContent).toContain("10 min");
    expect(screen.getByText("Limit 400 %")).toBeInTheDocument();
  });

  it("breaks the line where a point says so (reset or missing live interval)", () => {
    const points = [0, 10_000, 20_000, 30_000].map((offset, index) => ({
      at: TO - MINUTE + offset,
      value: 10,
      breakBefore: index === 2,
    }));
    const { container } = chart({ series: cpuSeries(points), from: TO - MINUTE });
    expect(container.querySelectorAll('polyline[data-series="cpu"]')).toHaveLength(2);
  });

  it("raises the axis above the limit and draws the limit at its value", () => {
    const points = storedCpu.map((point, index) => ({
      ...point,
      value: index === 30 ? 600 : point.value,
    }));
    const { container } = chart({ series: cpuSeries(points) });
    expect(screen.getByText("Limit 400 % (dashed) · top 600 %")).toBeInTheDocument();
    const line = container.querySelector("[data-history-limit]");
    // 80 px plot, top 600: 400 sits at a third from the top.
    expect(Number(line?.getAttribute("y1"))).toBeCloseTo(80 - (400 / 600) * 80);
  });

  it("shows the times in the account's zone, also after the setting changes", () => {
    const zoneTime = (timeZone: string) =>
      new Intl.DateTimeFormat("en", { hour: "numeric", minute: "2-digit", timeZone }).format(FROM);
    // The browser zone of the test run differs from both account zones below.
    expect(zoneTime("Asia/Tokyo")).not.toBe(zoneTime("America/New_York"));
    setDisplayTimeZone("Asia/Tokyo");
    const { container } = chart();
    const axisStart = () => container.querySelector("figcaption span")?.textContent;
    expect(axisStart()).toBe(zoneTime("Asia/Tokyo"));
    act(() => setDisplayTimeZone("America/New_York"));
    expect(axisStart()).toBe(zoneTime("America/New_York"));
  });

  it("moves a cursor with the arrow keys and reads the value at it", () => {
    const { container } = chart();
    const plot = screen.getByRole("img", { name: "CPU, last hour" });
    const readout = () => container.querySelector("[data-history-readout]")?.textContent ?? "";
    expect(readout()).toContain("now");
    expect(plot).toHaveAttribute("tabindex", "0");
    // From the newest minute four steps back: the spike five minutes ago.
    for (let step = 0; step < 4; step++) fireEvent.keyDown(plot, { key: "ArrowLeft" });
    expect(readout()).toContain("380 %");
    expect(container.querySelector("[data-history-cursor]")).not.toBeNull();
    fireEvent.keyDown(plot, { key: "Escape" });
    expect(readout()).toContain("now");
  });

  it("has no keyboard stop and no gap note without samples", () => {
    const { container } = chart({ series: cpuSeries([]), limit: undefined });
    expect(screen.getByText("No samples in this range yet.")).toBeInTheDocument();
    expect(screen.getByRole("img", { name: "CPU, last hour" })).not.toHaveAttribute("tabindex");
    expect(container.querySelector("[data-history-gaps]")).toBeNull();
  });
});

describe("ServerUsageHistory (Task: TASK-0342 AC-07)", () => {
  it("loads the range the chips pick and switches the metric", async () => {
    const ranges: string[] = [];
    server.use(
      http.get(PATH, ({ request }) => {
        ranges.push(new URL(request.url).searchParams.get("range") ?? "");
        return HttpResponse.json(history());
      }),
    );
    const user = userEvent.setup();
    renderWithProviders(<ServerUsageHistory serverId="srv_1" samples={[]} />);
    expect(await screen.findByRole("img", { name: "CPU, last hour" })).toBeInTheDocument();
    const metric = screen.getByRole("group", { name: "Metric" });
    const range = screen.getByRole("group", { name: "Time range" });
    expect(within(metric).getByRole("button", { name: "CPU" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await user.click(within(range).getByRole("button", { name: "24 h" }));
    expect(await screen.findByRole("img", { name: "CPU, last 24 hours" })).toBeInTheDocument();
    await user.click(within(metric).getByRole("button", { name: "Network" }));
    expect(screen.getByRole("img", { name: "Network, last 24 hours" })).toBeInTheDocument();
    expect(screen.getByText("Received")).toBeInTheDocument();
    expect(screen.getByText("Sent")).toBeInTheDocument();
    expect(ranges).toEqual(["1h", "24h"]);
  });

  it("aborts the old range's request when the range changes", async () => {
    let aborted = false;
    server.use(
      http.get(PATH, ({ request }) => {
        if (new URL(request.url).searchParams.get("range") === "24h") {
          return HttpResponse.json(history());
        }
        return new Promise<Response>((resolve) => {
          request.signal.addEventListener("abort", () => {
            aborted = true;
            resolve(HttpResponse.json(history()));
          });
        });
      }),
    );
    const user = userEvent.setup();
    renderWithProviders(<ServerUsageHistory serverId="srv_1" samples={[]} />);
    const range = screen.getByRole("group", { name: "Time range" });
    await user.click(within(range).getByRole("button", { name: "24 h" }));
    expect(await screen.findByRole("img", { name: "CPU, last 24 hours" })).toBeInTheDocument();
    await waitFor(() => expect(aborted).toBe(true));
  });

  it("treats a null CPU limit as unlimited even when the server prop has one", async () => {
    server.use(http.get(PATH, () => HttpResponse.json(history({ cpu_percent: null }))));
    const { container } = renderWithProviders(
      <ServerMeters
        samples={[]}
        windowMs={600_000}
        cpuLimitPercent={400}
        historyServerId="srv_1"
      />,
    );
    // TASK-0433: the history waits behind its disclosure and loads when opened.
    fireEvent.click(screen.getByText("History (24 h)"));
    await screen.findByRole("img", { name: "CPU, last hour" });
    const scale = container.querySelector("[data-history-scale]")?.textContent ?? "";
    expect(scale).not.toContain("Limit");
    expect(scale).toContain("Top");
  });

  it("shows the cause and retries after a failed load", async () => {
    let calls = 0;
    server.use(
      http.get(PATH, () => {
        calls += 1;
        return calls === 1
          ? HttpResponse.json(
              { type: "about:blank", title: "Internal", status: 500, code: "internal" },
              { status: 500, headers: { "Content-Type": "application/problem+json" } },
            )
          : HttpResponse.json(history());
      }),
    );
    const user = userEvent.setup();
    renderWithProviders(<ServerUsageHistory serverId="srv_1" samples={[]} />);
    const alert = await screen.findByRole("alert");
    await user.click(within(alert).getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(screen.getByRole("img", { name: "CPU, last hour" })).toBeVisible());
  });
});
