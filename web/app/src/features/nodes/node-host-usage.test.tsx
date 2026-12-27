// TASK-0596 (F2-UI-08): load, swap and disks under the charts, and never a zero
// for what the node did not send.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { asksForLocalNetwork } from "@/features/nodes/node-local-network";
import { hostReading } from "@/features/nodes/node-usage";
import type { Node, Schemas } from "@/lib/api";
import { makeResourceNode } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const GIB = 1024 ** 3;
const PAGE = "/admin/nodes/node_01jd0000000000000000000001";

function serve(
  sample: Partial<Schemas["NodeStatsSample"]>,
  disks?: Schemas["NodeDisk"][],
  node: Partial<Node> = {},
) {
  signIn();
  serveAdminServers([]);
  const made = makeResourceNode(node);
  server.use(
    onGet("/api/application/nodes/{node_id}", () => json(made)),
    onGet("/api/application/nodes/{node_id}/stats", () =>
      json({
        node_id: made.id,
        samples: [
          {
            sampled_at: new Date().toISOString(),
            cpu_usage_permille: 1400,
            memory_total_bytes: 16 * GIB,
            memory_available_bytes: 6 * GIB,
            data_capacity_bytes: 100 * GIB,
            data_free_bytes: 57 * GIB,
            ...sample,
          },
        ],
        ...(disks === undefined ? {} : { disks }),
      }),
    ),
  );
}

const usage = async () => {
  await waitFor(() => expect(document.querySelector("[data-host-usage]")).not.toBeNull());
  return within(screen.getByRole("region", { name: "Usage" }));
};
const value = (id: string) => document.querySelector(`[data-usage-value="${id}"]`);

const load = { load_avg1_permille: 1240, load_avg5_permille: 980, load_avg15_permille: 800 };

describe("host readings", () => {
  it("shows load, swap and one meter per disk with what is on it", async () => {
    serve({ ...load, swap_total_bytes: 8 * GIB, swap_used_bytes: 2 * GIB }, [
      { mount_point: "/", total_bytes: 80 * GIB, used_bytes: 20 * GIB, purposes: ["root", "logs"] },
      { mount_point: "/srv", total_bytes: 100 * GIB, used_bytes: 96 * GIB, purposes: ["data"] },
    ]);
    renderApp(PAGE);
    const panel = await usage();
    expect(value("load")).toHaveTextContent("1.24 · 0.98 · 0.8 (1, 5 and 15 min)");
    expect(value("swap")).toHaveTextContent("2 GiB / 8 GiB · 25%");
    expect(panel.getByRole("meter", { name: "/ · System, Logs" })).toHaveAttribute("value", "25");
    expect(panel.getByRole("meter", { name: "/srv · Server data" })).toHaveAttribute(
      "aria-valuetext",
      "96 GiB / 100 GiB · 96%, at the limit",
    );
  });

  it("says that a node has no swap instead of showing 0 of 0", async () => {
    serve({ ...load, swap_total_bytes: 0, swap_used_bytes: 0 }, undefined, {
      swap_accounting: "unsupported",
    });
    renderApp(PAGE);
    const panel = await usage();
    expect(value("swap")).toHaveTextContent("This node has no swap");
    expect(panel.getByText(/The kernel of this node does not limit swap/)).toBeInTheDocument();
  });

  it("leaves out what is missing and gives an old daemon one sentence", async () => {
    serve({});
    renderApp(PAGE);
    const panel = await usage();
    expect(panel.getByText(/does not report load, swap and single disks yet/)).toBeInTheDocument();
    expect(value("load")).toBeNull();
    expect(value("swap")).toBeNull();
    const sample = { ...load, load_avg15_permille: undefined };
    expect(hostReading({ node_id: "n", samples: [sample as never], disks: [] })).toEqual({
      load: undefined,
      swap: undefined,
      disks: undefined,
    });
  });
});

describe("the local network notice (F2-AO-16)", () => {
  it.each([
    ["https://192.168.1.20:8443", ["https://panel.example.com"], true],
    ["https://[fd00::20]:8443", ["https://203.0.113.9"], true],
    ["https://node.lan:8443", [null, "https://panel.example.com"], true],
    ["https://203.0.113.5:8443", ["https://panel.example.com"], false],
    ["https://node.example.com:8443", ["https://panel.example.com"], false],
    // One of the two addresses of the panel is private as well: no question.
    ["https://10.0.0.5:8443", ["https://panel.example.com", "https://10.0.0.2"], false],
    ["https://10.0.0.5:8443", ["http://localhost:3000"], false],
    ["https://10.0.0.5:8443", [null], false],
  ])("node %s, panel %j: %s", (node, panels, expected) => {
    expect(asksForLocalNetwork(node, panels)).toBe(expected);
  });
});
