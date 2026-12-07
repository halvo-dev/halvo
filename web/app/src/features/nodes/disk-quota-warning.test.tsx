// TASK-0330: a node with soft disk limits shows a compact warning with the
// why and the fix behind a closed disclosure, on its page and on its card.
import { screen, within } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";
import type { Node } from "@/lib/api";
import { makeResourceNode, makeResourceServer } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const NODE_ID = "node_01jd0000000000000000000001";

function serveNode(node: Node) {
  serveAdminServers([makeResourceServer()]);
  server.use(
    onGet("/api/application/nodes/{node_id}", () => json(node)),
    onGet("/api/application/nodes", () => json({ data: [node], next_cursor: null })),
    onGet("/api/application/activity", () => json({ data: [], next_cursor: null })),
  );
}

function warning(root: ParentNode = document): HTMLElement | null {
  return root.querySelector("[data-warning=disk-quota-mode]");
}

describe("disk quota mode warning (TASK-0330)", () => {
  beforeEach(() => signIn());

  // Task: TASK-0330 AC-02
  it("shows the measured warning on the node page with a closed disclosure and the docs link", async () => {
    serveNode(makeResourceNode({ disk_quota_mode: "measured" }));
    const { user } = renderApp(`/admin/nodes/${NODE_ID}`);
    await screen.findByRole("region", { name: "Host" });
    const callout = warning();
    if (callout === null) throw new Error("no disk quota warning");
    expect(callout).toHaveAttribute("data-quota-mode", "measured");
    expect(callout).toHaveTextContent("Disk limits are only measured, not enforced");
    expect(callout).toHaveTextContent("Until the next measurement");
    // A static hint: no live region.
    expect(callout).not.toHaveAttribute("role");
    const details = callout.querySelector("details");
    expect(details).not.toHaveAttribute("open");
    // The summary is a native, focusable disclosure (Enter/Space opening is
    // the browser's and covered by the TASK-0330 Playwright spec).
    const summary = within(callout).getByText("Why and how to fix this").closest("summary");
    if (summary === null) throw new Error("no summary");
    summary.focus();
    expect(summary).toHaveFocus();
    await user.click(summary);
    expect(details).toHaveAttribute("open");
    expect(callout).toHaveTextContent(/longer than 30 seconds/);
    expect(callout).toHaveTextContent("sudo halvod doctor --probe");
    const link = within(callout).getByRole("link", { name: /Getting hard quotas/ });
    expect(link).toHaveAttribute(
      "href",
      expect.stringContaining("docs/operator/nodes.md#getting-hard-quotas"),
    );
    expect(link).toHaveAttribute("target", "_blank");
  });

  // Task: TASK-0330 AC-02
  it("names the userns cause for project quotas without userns-remap", async () => {
    serveNode(makeResourceNode({ disk_quota_mode: "project_quota_without_userns" }));
    renderApp(`/admin/nodes/${NODE_ID}`);
    await screen.findByRole("region", { name: "Host" });
    expect(warning()).toHaveTextContent("Disk limits are not fully enforced");
    expect(warning()).toHaveTextContent(/user namespace remapping/);
  });

  // Task: TASK-0330 AC-02
  it.each([
    ["project_quota", "project_quota"],
    ["unknown before the first Hello", null],
  ] as const)("stays quiet for %s", async (_label, mode) => {
    serveNode(makeResourceNode({ disk_quota_mode: mode }));
    renderApp(`/admin/nodes/${NODE_ID}`);
    await screen.findByRole("region", { name: "Host" });
    expect(warning()).toBeNull();
  });

  // Task: TASK-0330 AC-02
  it("shows the same warning on the node's card in the list", async () => {
    serveNode(makeResourceNode({ disk_quota_mode: "measured" }));
    renderApp("/admin/nodes");
    const card = await screen.findByRole("article", { name: "node-1" });
    expect(warning(card)).toHaveTextContent("Disk limits are only measured, not enforced");
    expect(within(card).getByText("Why and how to fix this")).toBeInTheDocument();
  });

  // Task: TASK-0330 AC-02
  it("renders in German with Sie", async () => {
    serveNode(makeResourceNode({ disk_quota_mode: "measured" }));
    const { user } = renderApp(`/admin/nodes/${NODE_ID}`, { locale: "de" });
    await screen.findByRole("region", { name: "Host" });
    const callout = warning();
    expect(callout).toHaveTextContent("Speicherlimits nur gemessen, nicht hart durchgesetzt");
    await user.click(screen.getByText("Ursache und Abhilfe"));
    expect(callout).toHaveTextContent(/legen Sie das Serververzeichnis/);
    expect(callout).toHaveTextContent(/länger als 30 Sekunden/);
  });
});
