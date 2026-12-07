// SPEC-0012 D54 (S-14, T-C01): the node page shows the node's matched runtime
// advisories with severity, installed and fixed version, links only real CVE
// IDs, and notices an outdated or missing advisory list.
import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { cveUrl } from "@/features/nodes/node-advisories";
import type { Node, Schemas } from "@/lib/api";
import { makeResourceNode } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const NODE_ID = "node_01jd0000000000000000000001";

const runc = (id: string): Schemas["RuntimeAdvisoryMatch"] => ({
  id,
  severity: "high",
  matches: [{ component: "runc", installed: "1.2.5", fixed: "1.2.8" }],
});

function vulnerableNode(overrides: Partial<Node> = {}): Node {
  return makeResourceNode({
    checks: [{ id: "runtime_advisories", status: "warning" }],
    runtime_advisories: [runc("CVE-2025-31133"), runc("CVE-2025-52565"), runc("CVE-2025-52881")],
    runtime_versions: {
      docker: "29.4.3",
      containerd: "v2.1.4",
      runc: "1.2.5",
      kernel: "6.8.0-87-generic",
    },
    advisory_list: "verified",
    advisories_issued_at: "2026-11-20T00:00:00Z",
    ...overrides,
  });
}

// TASK-0309: a compact Callout (density rule 10); static page content, so
// no live region.
async function findAlert(title: string): Promise<HTMLElement> {
  const heading = await screen.findByText(title);
  const alert = heading.closest<HTMLElement>('[data-slot="callout"]');
  if (alert === null) throw new Error("the title is not inside a callout");
  expect(alert).not.toHaveAttribute("role");
  return alert;
}

function serveNode(node: Node) {
  serveAdminServers([]);
  server.use(onGet("/api/application/nodes/{node_id}", () => json(node)));
}

describe("node page runtime advisory warning (SPEC-0012 D54)", () => {
  it("lists every matched advisory with severity and fixed version", async () => {
    signIn();
    serveNode(vulnerableNode());
    renderApp(`/admin/nodes/${NODE_ID}`);
    const alert = await findAlert("Known vulnerability in the container runtime");
    expect(alert).toHaveTextContent("Servers keep running");
    // Task: TASK-0309 AC-01
    // The advisories sit behind the closed disclosure; the risk stays visible.
    expect(screen.getByText(/container escape may be possible/)).toBeVisible();
    const list = within(alert).getByRole("list", { name: "Matched advisories" });
    expect(list).not.toBeVisible();
    for (const id of ["CVE-2025-31133", "CVE-2025-52565", "CVE-2025-52881"]) {
      expect(within(list).getByRole("link", { name: new RegExp(id) })).toHaveAttribute(
        "href",
        `https://www.cve.org/CVERecord?id=${id}`,
      );
    }
    expect(list).toHaveTextContent("Severity: high");
    expect(list).toHaveTextContent("runc 1.2.5 is installed; fixed in 1.2.8.");
    expect(screen.getByRole("region", { name: "Checks" })).toHaveTextContent(
      "Runtime vulnerabilities",
    );
  });

  it("renders the German warning with Sie", async () => {
    signIn();
    serveNode(vulnerableNode());
    renderApp(`/admin/nodes/${NODE_ID}`, { locale: "de" });
    const alert = await findAlert("Bekannte Sicherheitslücke in der Container-Laufzeit");
    expect(alert).toHaveTextContent("Aktualisieren Sie eine der genannten Komponenten");
    expect(alert).toHaveTextContent("Schweregrad: hoch");
    expect(alert).toHaveTextContent("runc 1.2.5 ist installiert; behoben in 1.2.8.");
  });

  it("shows no warning without a match and a notice for an outdated or missing list", async () => {
    signIn();
    serveNode(vulnerableNode({ runtime_advisories: [], advisory_list: "outdated" }));
    renderApp(`/admin/nodes/${NODE_ID}`);
    expect(await screen.findByText("The vulnerability list is outdated")).toBeInTheDocument();
    expect(
      screen.queryByText("Known vulnerability in the container runtime"),
    ).not.toBeInTheDocument();
  });

  it("explains a daemon without release keys", async () => {
    signIn();
    serveNode(
      vulnerableNode({
        runtime_advisories: [],
        advisory_list: "keys_missing",
        advisories_issued_at: null,
      }),
    );
    renderApp(`/admin/nodes/${NODE_ID}`);
    expect(
      await screen.findByText("The node cannot check for runtime vulnerabilities"),
    ).toBeInTheDocument();
    expect(screen.getByText(/The daemon has no release keys/)).toBeInTheDocument();
  });

  it("shows nothing for a node that does not report advisories", async () => {
    signIn();
    serveNode(makeResourceNode());
    renderApp(`/admin/nodes/${NODE_ID}`);
    await screen.findByRole("heading", { level: 1, name: "node-1" });
    expect(
      screen.queryByText("Known vulnerability in the container runtime"),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByText("The node cannot check for runtime vulnerabilities"),
    ).not.toBeInTheDocument();
  });

  it("links only CVE IDs, never node-supplied URLs", () => {
    expect(cveUrl("CVE-2025-31133")).toBe("https://www.cve.org/CVERecord?id=CVE-2025-31133");
    expect(cveUrl("GHSA-xxxx-xxxx-xxxx")).toBeUndefined();
    expect(cveUrl('CVE-2025-1"><script>')).toBeUndefined();
  });
});
