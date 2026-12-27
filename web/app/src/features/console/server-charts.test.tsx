// The live usage meters (TASK-0342 meter list A) and parity E2-01 (FT-R1d):
// the network row names the received counter "Received" and the sent counter
// "Sent" (rx → Received, tx → Sent), in both locales.
import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { ServerMeters } from "@/features/console/server-charts";
import type { StatsSample } from "@/features/console/use-console";
import { formatByteRate, getUnitSystem } from "@/lib/format";
import { makeResourceServer } from "@/mocks/fixtures";
import { renderWithProviders } from "@/test/render";

const GIB = 1024 ** 3;

/** Three samples 10 s apart: rx grows by 20 000 B (2 000 B/s), tx by 70 B (7 B/s). */
function samplesOf(memory: readonly number[], memoryMax: number): StatsSample[] {
  return memory.map((bytes, index) => ({
    at: index * 10_000,
    sampled_at: new Date(index * 10_000).toISOString(),
    cpu_usage_permille: 100,
    memory_current_bytes: bytes,
    memory_max_bytes: memoryMax,
    network_rx_bytes: 5_000 + index * 20_000,
    network_tx_bytes: 300 + index * 70,
    disk_used_bytes: 1_000,
    disk_state: "ok",
  }));
}

function row(container: HTMLElement, selector: string): HTMLElement {
  const element = container.querySelector<HTMLElement>(selector);
  if (element === null) throw new Error(`no ${selector}`);
  return element;
}

/** How the three bars are filled: in their metric's colour, or quiet. */
function fills(container: HTMLElement): string[] {
  return ["cpu", "memory", "disk"].map((id) =>
    row(container, `[data-usage="${id}"] [data-meter] rect:nth-child(2)`)
      .getAttribute("class")
      ?.includes("fill-foreground/25")
      ? "quiet"
      : id,
  );
}

describe("ServerMeters network labels (parity E2-01)", () => {
  it.each([
    ["en", "Received", "Sent"],
    ["de", "Empfangen", "Gesendet"],
  ] as const)(
    "maps rx to %s's received label and tx to the sent label",
    (locale, received, sent) => {
      const { container } = renderWithProviders(
        <ServerMeters samples={samplesOf([1_000, 1_000, 1_000], 0)} windowMs={600_000} />,
        { locale },
      );
      const rx = formatByteRate(2_000, locale, getUnitSystem());
      const tx = formatByteRate(7, locale, getUnitSystem());
      expect(rx).not.toBe(tx);
      const rxText = row(container, '[data-rate="rx"]').textContent ?? "";
      const txText = row(container, '[data-rate="tx"]').textContent ?? "";
      expect(rxText).toContain(received);
      expect(rxText).toContain(rx);
      expect(rxText).not.toContain(tx);
      expect(txText).toContain(sent);
      expect(txText).toContain(tx);
      // Received comes first, as in the arrow order ↓ ↑.
      const order = [...container.querySelectorAll("[data-rate]")].map((item) =>
        item.getAttribute("data-rate"),
      );
      expect(order).toEqual(["rx", "tx"]);
    },
  );
});

describe("ServerMeters meter list (Task: TASK-0342 AC-05)", () => {
  it("reads value / limit with a bar, amber from 85 %, a peak tick and the peak for screen readers", () => {
    // 6, 7.2 then 7 GiB of 8 GiB: now 87.5 % (near), peak 90 %.
    const { container } = renderWithProviders(
      <ServerMeters
        samples={samplesOf([6 * GIB, 7.2 * GIB, 7 * GIB], 8 * GIB)}
        windowMs={600_000}
        cpuLimitPercent={400}
      />,
    );
    const memory = row(container, '[data-usage="memory"]');
    expect(row(memory, "[data-usage-value]").textContent).toMatch(/7 GiB \/ 8 GiB/);
    expect(memory.textContent).toContain("near the limit");
    expect(memory.textContent).toContain("peak 7.2 GiB");
    const bar = row(memory, "[data-meter]");
    expect(bar.getAttribute("data-level")).toBe("near");
    expect(bar.querySelector("[data-meter-peak]")).not.toBeNull();
    // CPU 10 % of 400 %: neutral, no warning.
    const cpu = row(container, '[data-usage="cpu"]');
    expect(row(cpu, "[data-meter]").getAttribute("data-level")).toBe("ok");
    expect(cpu.textContent).toContain("/ 400");
    expect(cpu.textContent).not.toContain("limit");
  });

  it("says 'no limit' and draws no scale without a limit", () => {
    const { container } = renderWithProviders(
      <ServerMeters samples={samplesOf([GIB, GIB, GIB], 0)} windowMs={600_000} />,
    );
    for (const id of ["cpu", "memory"]) {
      const meter = row(container, `[data-usage="${id}"]`);
      expect(meter.textContent).toContain("no limit");
      expect(meter.querySelector("[data-meter]")).toBeNull();
    }
  });

  it("dims the values when the console is not connected and says why", () => {
    const { container } = renderWithProviders(
      <ServerMeters samples={samplesOf([GIB, GIB, GIB], 8 * GIB)} windowMs={600_000} stale />,
    );
    expect(row(container, "[data-meters-note]").textContent).toContain("not connected");
    const fill = row(container, '[data-usage="memory"] [data-meter] rect:nth-child(2)');
    expect(fill.getAttribute("class")).toContain("fill-foreground/25");
  });

  // Review r4 finding 1: a suspended or just stopped server showed old numbers in live colours.
  it("dims the panel's last sample: it is not live", () => {
    const { container } = renderWithProviders(
      <ServerMeters
        samples={[]}
        windowMs={600_000}
        cpuLimitPercent={400}
        fallback={makeResourceServer().resources}
      />,
    );
    expect(row(container, "[data-meters-note]").textContent).toContain("the panel's last sample");
    expect(fills(container)).toEqual(["quiet", "quiet", "quiet"]);
  });

  it("dims the last frames of a server that has stopped and says so", () => {
    const { container } = renderWithProviders(
      <ServerMeters
        samples={samplesOf([GIB, GIB, GIB], 8 * GIB)}
        windowMs={600_000}
        cpuLimitPercent={400}
        diskLimitBytes={2_000}
        unavailable="offline"
      />,
    );
    expect(row(container, "[data-meters-note]").textContent).toContain("the server is not running");
    expect(fills(container)).toEqual(["quiet", "quiet", "quiet"]);
    expect(row(container, '[data-rate="rx"]').innerHTML).toContain("text-muted-foreground");
  });

  it("keeps the colours for live values", () => {
    const { container } = renderWithProviders(
      <ServerMeters
        samples={samplesOf([GIB, GIB, GIB], 8 * GIB)}
        windowMs={600_000}
        cpuLimitPercent={400}
        diskLimitBytes={2_000}
      />,
    );
    expect(fills(container)).toEqual(["cpu", "memory", "disk"]);
  });

  it("keeps every row with dashes before the first sample", () => {
    const { container } = renderWithProviders(<ServerMeters samples={[]} windowMs={600_000} />);
    expect(screen.getByText("Waiting for the first sample…")).toBeInTheDocument();
    for (const id of ["cpu", "memory", "disk", "network"]) {
      expect(row(container, `[data-usage="${id}"]`).textContent).toContain("No data");
    }
  });
});

describe("ServerMeters broken numbers (Task: TASK-0342 AC-05)", () => {
  it("shows a dash, not NaN, for a non-finite sample", () => {
    const broken = samplesOf([GIB], 8 * GIB).map((sample) => ({
      ...sample,
      memory_current_bytes: Number.NaN,
      cpu_usage_permille: Number.POSITIVE_INFINITY,
    }));
    const { container } = renderWithProviders(
      <ServerMeters samples={broken} windowMs={600_000} cpuLimitPercent={400} />,
    );
    expect(container.textContent).not.toMatch(/NaN|Infinity|∞/);
    expect(row(container, '[data-usage="memory"]').textContent).toContain("No data");
    expect(screen.queryAllByRole("meter")).toHaveLength(0);
  });
});

// Task: TASK-0590 AC-01
describe("ServerMeters disk access", () => {
  const withIo = (samples: StatsSample[], step: number) =>
    samples.map((sample, index) => ({
      ...sample,
      block_io: { read_bytes: index * step, write_bytes: index * 3 * step },
    }));
  const samples = samplesOf([GIB, GIB, GIB], 8 * GIB);

  it.each([
    ["en", ["Read", "Written"], "Disk access"],
    ["de", ["Gelesen", "Geschrieben"], "Datenträgerzugriff"],
  ] as const)("shows what is read and written with units (%s)", (locale, labels, name) => {
    const { container } = renderWithProviders(
      <ServerMeters samples={withIo(samples, 15 * 1024 * 1024)} windowMs={600_000} />,
      { locale },
    );
    const disk = row(container, '[data-usage="block-io"]');
    expect(disk.textContent).toContain(name);
    const decimal = locale === "de" ? "1,5" : "1.5";
    const written = locale === "de" ? "4,5" : "4.5";
    expect(row(disk, '[data-rate="read"]').textContent).toBe(`${labels[0]}${decimal} MiB/s`);
    expect(row(disk, '[data-rate="write"]').textContent).toBe(`${labels[1]}${written} MiB/s`);
  });

  it("shows nothing, and no zero, for a node that does not send it", () => {
    const { container } = renderWithProviders(
      <ServerMeters samples={samples} windowMs={600_000} />,
    );
    expect(container.querySelector('[data-usage="block-io"]')).toBeNull();
    expect(container.textContent).not.toContain("Disk access");
    // The page still works at the old cadence.
    expect(row(container, '[data-rate="rx"]').textContent).toContain("2 KiB/s");
  });

  it("keeps its place with dashes until there is a rate", () => {
    const { container } = renderWithProviders(
      <ServerMeters samples={withIo(samples, 1).slice(0, 1)} windowMs={600_000} />,
    );
    const disk = row(container, '[data-usage="block-io"]');
    expect(row(disk, '[data-rate="read"]').textContent).toBe("Read—No data");
  });

  it("gives its place to the note when the values are no longer current", () => {
    const { container } = renderWithProviders(
      <ServerMeters samples={withIo(samples, 1)} windowMs={600_000} stale />,
    );
    expect(container.querySelector('[data-usage="block-io"]')).toBeNull();
    expect(container.querySelector("[data-meters-note]")).not.toBeNull();
  });

  it("does not announce the values: no live region around the meters", () => {
    const { container } = renderWithProviders(
      <ServerMeters samples={withIo(samples, 1)} windowMs={600_000} />,
    );
    expect(
      container.querySelector("[aria-live], [role=status], [role=log], [role=alert], output"),
    ).toBeNull();
  });
});
