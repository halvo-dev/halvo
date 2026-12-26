// Audit J-10: the node page checks on request whether this browser reaches
// the node and names the firewall port and `halvod doctor` when it does not.
import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Node } from "@/lib/api";
import { makeResourceNode } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const probe = vi.hoisted(() => vi.fn<(origin: string) => Promise<boolean>>());

vi.mock("@/lib/node-trust", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/lib/node-trust")>()),
  probeNodeTrust: probe,
}));

const NODE_ID = "node_01jd0000000000000000000001";

function serveNode(node: Node) {
  serveAdminServers([]);
  server.use(onGet("/api/application/nodes/{node_id}", () => json(node)));
}

async function section(): Promise<HTMLElement> {
  return screen.findByRole("region", { name: "Reachability from this browser" });
}

afterEach(() => probe.mockReset());

describe("node page reachability check (audit J-10)", () => {
  it("probes only on request and reports a reachable node", async () => {
    probe.mockResolvedValue(true);
    signIn();
    serveNode(makeResourceNode());
    renderApp(`/admin/nodes/${NODE_ID}`);
    const region = await section();
    expect(region).toHaveTextContent("node-1.example.com:8443");
    expect(probe).not.toHaveBeenCalled();
    const button = within(region).getByRole("button", { name: "Check reachability" });
    await userEvent.click(button);
    expect(await within(region).findByText("This browser reaches the node.")).toBeInTheDocument();
    expect(probe).toHaveBeenCalledWith("https://node-1.example.com:8443");
    expect(within(region).getByRole("button", { name: "Check again" })).toBe(button);
  });

  it("names the certificate, the firewall port and halvod doctor when it fails", async () => {
    probe.mockResolvedValue(false);
    signIn();
    serveNode(makeResourceNode());
    renderApp(`/admin/nodes/${NODE_ID}`);
    const region = await section();
    // TASK-0640 Q2: the check is one of the folded technical details.
    await userEvent.click(screen.getByText("Technical details"));
    const button = within(region).getByRole("button", { name: "Check reachability" });
    await userEvent.click(button);
    const alert = await within(region).findByRole("alert");
    expect(alert).toHaveTextContent("This browser cannot reach the node");
    expect(alert).toHaveTextContent("blocks port 8443");
    expect(alert).toHaveTextContent("sudo halvod doctor");
    // Task: TASK-0309 AC-01
    // Compact (density rule 10): the causes stay one visible line, the steps
    // sit behind the closed "How to fix this".
    expect(within(alert).getByText(/a firewall blocks port 8443/)).toBeVisible();
    expect(within(alert).getByText(/sudo halvod doctor/, { selector: "code" })).not.toBeVisible();
    const link = within(alert).getByRole("link", { name: "Open the node in a new tab" });
    expect(link).toHaveAttribute("href", "https://node-1.example.com:8443");
    expect(link).toHaveAttribute("rel", "noopener noreferrer");
    // The check button stays mounted and keeps the focus.
    expect(button).toHaveFocus();
    probe.mockResolvedValue(true);
    await userEvent.click(within(region).getByRole("button", { name: "Check again" }));
    expect(await within(region).findByText("This browser reaches the node.")).toBeInTheDocument();
    expect(within(region).queryByRole("alert")).not.toBeInTheDocument();
  });

  it("renders German copy with Sie", async () => {
    probe.mockResolvedValue(false);
    signIn();
    serveNode(makeResourceNode());
    renderApp(`/admin/nodes/${NODE_ID}`, { locale: "de" });
    const region = await screen.findByRole("region", { name: "Erreichbarkeit aus diesem Browser" });
    await userEvent.click(within(region).getByRole("button", { name: "Erreichbarkeit prüfen" }));
    const alert = await within(region).findByRole("alert");
    expect(alert).toHaveTextContent("Dieser Browser erreicht den Knoten nicht");
    expect(alert).toHaveTextContent("Öffnen Sie den Knoten in einem neuen Tab");
    expect(alert).toHaveTextContent("Port 8443");
  });

  it("is not shown for a cleartext development node", async () => {
    signIn();
    serveNode(makeResourceNode({ public_url: "http://127.0.0.1:8080" }));
    renderApp(`/admin/nodes/${NODE_ID}`);
    await screen.findByRole("heading", { level: 1, name: "node-1" });
    expect(
      screen.queryByRole("region", { name: "Reachability from this browser" }),
    ).not.toBeInTheDocument();
  });
});
