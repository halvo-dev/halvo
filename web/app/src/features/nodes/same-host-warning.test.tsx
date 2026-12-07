// TASK-0328 (threat T-D10): the node page and the add-node form warn, without
// blocking, when the node's public URL uses the panel's host name; the setup
// wizard's node step (node.sh --local) says that this is expected there.
import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { SameHostWarning, SEPARATE_HOST_NAMES_URL } from "@/features/nodes/same-host-warning";
import type { Node } from "@/lib/api";
import { makeResourceNode } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { makeSetupState } from "@/mocks/update-fixtures";
import { renderApp, signIn } from "@/test/app";
import { makeAuthState, serveAuthState } from "@/test/auth";
import { server } from "@/test/msw";
import { renderWithProviders } from "@/test/render";
import { serveAdminServers } from "@/test/servers";

const NODE_ID = "node_01jd0000000000000000000001";

function serveSettings(publicUrl: string) {
  server.use(
    onGet("/api/application/settings", () =>
      json({
        data: [
          {
            key: "app.public_url",
            type: "string",
            value: publicUrl,
            has_value: true,
            source: "database",
            locked: false,
          } as const,
        ],
      }),
    ),
  );
}

function serveNode(node: Node) {
  serveAdminServers([]);
  server.use(onGet("/api/application/nodes/{node_id}", () => json(node)));
}

function warning(): HTMLElement {
  const element = document.querySelector<HTMLElement>("[data-same-host-warning]");
  if (element === null) throw new Error("no same-host warning");
  return element;
}

describe("SameHostWarning", () => {
  // Task: TASK-0328 AC-01
  it("is a compact, static notice with the fix and the docs link behind a closed disclosure", () => {
    renderWithProviders(
      <SameHostWarning
        nodeUrl="https://Panel.Example.com.:8443"
        panelUrls={["https://panel.example.com"]}
      />,
    );
    const callout = warning();
    expect(callout).toHaveAttribute("data-same-host-warning", "remote");
    // A static hint: no live region (density rule 10).
    expect(callout).not.toHaveAttribute("role");
    expect(callout).toHaveTextContent("This node uses the panel's host name panel.example.com");
    expect(callout).toHaveTextContent(
      "The node receives your panel session with every console and file request.",
    );
    const details = callout.querySelector("details");
    expect(details).not.toBeNull();
    expect(details?.open).toBe(false);
    expect(within(callout).getByText("How to fix this")).toBeInTheDocument();
    // Inside the closed disclosure, so not in the accessibility tree yet.
    const link = callout.querySelector("details a");
    expect(link).toHaveTextContent("Panel and nodes on different host names");
    expect(link).toHaveAttribute("target", "_blank");
    expect(link).toHaveAttribute("href", SEPARATE_HOST_NAMES_URL);
    expect(SEPARATE_HOST_NAMES_URL).toMatch(
      /docs\/operator\/tls-and-domains\.md#panel-and-nodes-on-different-host-names$/,
    );
    expect(callout).toHaveTextContent("single-server install (node.sh --local)");
  });

  // Task: TASK-0328 AC-01
  it("says it is expected for the panel's own server in the local variant", () => {
    renderWithProviders(
      <SameHostWarning
        local
        nodeUrl="https://[2001:db8::1]:8443"
        panelUrls={["https://[2001:DB8:0::1]"]}
      />,
    );
    const callout = warning();
    expect(callout).toHaveAttribute("data-same-host-warning", "local");
    expect(callout).toHaveTextContent("Panel and node share the host name 2001:db8::1");
    expect(callout).toHaveTextContent(
      "That is expected when both run on this server, which you trust.",
    );
  });

  // Task: TASK-0328 AC-01
  it("renders nothing for a node on its own host name", () => {
    const { container } = renderWithProviders(
      <SameHostWarning
        nodeUrl="https://node1.panel.example.com:8443"
        panelUrls={["https://panel.example.com"]}
      />,
    );
    expect(container).toBeEmptyDOMElement();
  });

  // Task: TASK-0328 AC-03
  it("uses formal German (Sie)", () => {
    renderWithProviders(
      <SameHostWarning
        nodeUrl="https://panel.example.com:8443"
        panelUrls={["https://panel.example.com"]}
      />,
      { locale: "de" },
    );
    const text = warning().textContent ?? "";
    expect(text).toMatch(/Ihre/);
    expect(text).not.toMatch(/\b(du|dein|deine|dich|dir)\b/i);
  });
});

describe("node page", () => {
  // Task: TASK-0328 AC-01
  it("warns when the node shares the configured panel host", async () => {
    signIn();
    serveSettings("https://panel.example.com");
    serveNode(makeResourceNode({ public_url: "https://panel.example.com:8443" }));
    renderApp(`/admin/nodes/${NODE_ID}`);
    await screen.findByRole("heading", { level: 1, name: "node-1" });
    expect(
      await screen.findByText("This node uses the panel's host name", { exact: false }),
    ).toBeInTheDocument();
  });

  // Task: TASK-0328 AC-01
  it("warns when the node shares the host this tab uses", async () => {
    signIn();
    serveSettings("");
    serveNode(makeResourceNode({ public_url: `https://${window.location.hostname}:8443` }));
    renderApp(`/admin/nodes/${NODE_ID}`);
    await screen.findByRole("heading", { level: 1, name: "node-1" });
    expect(document.querySelector("[data-same-host-warning=remote]")).not.toBeNull();
  });

  // Task: TASK-0328 AC-01
  it("stays quiet for a node on its own host name", async () => {
    signIn();
    serveSettings("https://panel.example.com");
    serveNode(makeResourceNode({ public_url: "https://node-1.example.com:8443" }));
    renderApp(`/admin/nodes/${NODE_ID}`);
    await screen.findByRole("heading", { level: 1, name: "node-1" });
    await screen.findByRole("region", { name: "Host" });
    expect(document.querySelector("[data-same-host-warning]")).toBeNull();
  });
});

describe("add-node form", () => {
  // Task: TASK-0328 AC-01
  it("shows the warning while the URL uses the panel host and describes the field with it", async () => {
    signIn();
    serveSettings("https://panel.example.com");
    server.use(onGet("/api/application/nodes", () => json({ data: [], next_cursor: null })));
    const { user } = renderApp("/admin/nodes");
    await user.click(await screen.findByRole("button", { name: /add a node/i }));
    const url = await screen.findByLabelText("Public URL");
    await user.type(url, "https://node1.example.com:8443");
    expect(document.querySelector("[data-same-host-warning]")).toBeNull();
    expect(url.getAttribute("aria-describedby") ?? "").not.toMatch(/same-host/);

    await user.clear(url);
    await user.type(url, "https://PANEL.example.com:8443");
    const callout = warning();
    expect(callout).toHaveAttribute("data-same-host-warning", "remote");
    expect(url.getAttribute("aria-describedby")?.split(" ")).toContain(callout.id);
    // Not blocking: the submit button stays enabled.
    expect(screen.getByRole("button", { name: "Create node" })).toBeEnabled();
  });
});

describe("setup wizard node step", () => {
  // Task: TASK-0328 AC-01
  it("shows the local variant for the prefilled node on the panel's own host", async () => {
    serveSettings("https://panel.example.com");
    serveAuthState(makeAuthState());
    server.use(
      onGet("/api/setup/state", () => json(makeSetupState("node"))),
      onGet("/api/application/nodes", () => json({ data: [], next_cursor: null })),
    );
    renderApp("/setup");
    expect(await screen.findByLabelText("Public URL")).toHaveValue(
      "https://panel.example.com:8443",
    );
    const callout = await screen.findByText("Panel and node share the host name", {
      exact: false,
    });
    expect(callout.closest("[data-same-host-warning]")).toHaveAttribute(
      "data-same-host-warning",
      "local",
    );
    expect(document.querySelector("[data-same-host-warning=remote]")).toBeNull();
  });
});
