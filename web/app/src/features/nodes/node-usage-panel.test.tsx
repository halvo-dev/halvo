// TASK-0640 Q2: the usage panel of the node page names the current value once,
// beside the curve, and never invents one.
import { screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Node } from "@/lib/api";
import { makeResourceNode } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const GIB = 1024 ** 3;

function serve(node: Node) {
  serveAdminServers([]);
  const now = Date.now();
  const samples = [120_000, 60_000, 0].map((ago) => ({
    sampled_at: new Date(now - ago).toISOString(),
    cpu_usage_permille: 1400,
    memory_total_bytes: 16 * GIB,
    memory_available_bytes: 6 * GIB,
    data_capacity_bytes: 100 * GIB,
    data_free_bytes: 57 * GIB,
  }));
  server.use(
    onGet("/api/application/nodes/{node_id}", () => json(node)),
    onGet("/api/application/nodes/{node_id}/stats", () => json({ node_id: node.id, samples })),
  );
}

async function row(metric: string): Promise<HTMLElement> {
  return waitFor(() => {
    const element = document.querySelector<HTMLElement>(
      `[data-node-usage] [data-usage=${metric}]:has([data-history-readout])`,
    );
    if (element === null) throw new Error(`no ${metric} row`);
    return element;
  });
}

/** The value line: the first `dd` of the row. */
const valueLine = (element: HTMLElement) => element.querySelector("dd");

describe("the usage panel of a node", () => {
  it("puts the current share into the value line", async () => {
    signIn();
    serve(makeResourceNode());
    renderApp("/admin/nodes/node_01jd0000000000000000000001");
    // 1400 ‰ of 8 logical CPUs.
    expect(valueLine(await row("cpu"))).toHaveTextContent(/^1\.4 of 8 cores · 18%$/);
    expect(valueLine(await row("memory"))).toHaveTextContent(/^10 GiB \/ 16 GiB · 63%$/);
    expect(valueLine(await row("disk"))).toHaveTextContent(/^43 GiB \/ 100 GiB · 43%$/);
  });

  it("names no share when the cores are unknown and says so in the plot", async () => {
    signIn();
    serve(makeResourceNode({ cpu_cores: [] }));
    renderApp("/admin/nodes/node_01jd0000000000000000000001");
    const cpu = await row("cpu");
    expect(valueLine(cpu)).toHaveTextContent(/^1\.4 cores$/);
    expect(cpu.querySelector("[data-history-readout]")).toHaveTextContent("no sample");
    expect(screen.queryByText(/NaN/)).not.toBeInTheDocument();
  });
});
