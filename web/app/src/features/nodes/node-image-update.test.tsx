// TASK-0685: a node that says it runs as a Docker image gets the Compose
// commands on its page, and no page offers to update it from the panel.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import {
  DAEMON_IMAGE_COMMANDS,
  daemonImageLine,
  NODE_IMAGE_UPDATE_URL,
} from "@/features/updates/update-model";
import type { Node } from "@/lib/api";
import { makeNode, makeResourceNode, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost } from "@/mocks/http";
import {
  makeNodeUpdateState,
  makeRelease,
  makeUpdateOverview,
  makeUpdateRun,
} from "@/mocks/update-fixtures";
import { renderApp, signIn } from "@/test/app";
import { makeAuthState, serveAuthState } from "@/test/auth";
import { server as network } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const IMAGE = "node_01jd0000000000000000000001";
const NATIVE = "node_01jd0000000000000000000002";
const RUN = "upd_01jd0000000000000000000009";

// The daemon refused an earlier run: the deployment explains it better than
// "self-update turned off".
const refusedRun = makeUpdateRun({
  id: RUN,
  target: "node",
  node_id: IMAGE,
  from_version: "1.0.0",
  to_version: "1.1.0",
  state: "failed",
  step: "fetch",
  failed_step: "fetch",
  error_code: "feature_unavailable",
});

const OVERVIEW = makeUpdateOverview({
  current: { version: "1.2.3", contract_version: "v1.13" },
  available: makeRelease(),
  runs: [refusedRun],
  nodes: [
    makeNodeUpdateState({ version: "1.0.0", run: refusedRun }),
    makeNodeUpdateState({ node_id: NATIVE, name: "node-2", version: "1.0.0" }),
  ],
});

function serve(deployment: NonNullable<Node["deployment"]> | null | "absent" = "image") {
  const reported = deployment === "absent" ? {} : { deployment };
  network.use(
    onGet("/api/application/updates", () => json(OVERVIEW)),
    onGet("/api/application/nodes", () =>
      json({
        data: [makeNode(reported), makeNode({ id: NATIVE, name: "node-2", deployment: "native" })],
        next_cursor: null,
      }),
    ),
    onGet("/api/application/nodes/{node_id}", () => json(makeResourceNode(reported))),
    onGet("/api/application/activity", () => json({ data: [], next_cursor: null })),
  );
  serveAdminServers([]);
}

const callout = (container: HTMLElement) =>
  container.querySelector<HTMLElement>('[data-slot="callout"][data-deployment="image"]');

describe("a node that runs as a Docker image (TASK-0685)", () => {
  // Task: TASK-0685 AC-02
  it("shows the Compose commands with copy buttons on the node page", async () => {
    signIn();
    serve();
    const { container, user } = renderApp(`/admin/nodes/${IMAGE}`);
    expect(await screen.findByText("This node runs as a Docker image")).toBeVisible();
    const notice = callout(container) as HTMLElement;
    // One notice about updates, not two.
    expect(container.querySelector('[data-self-update="off"]')).toBeNull();
    expect(
      within(notice).getByRole("link", { name: /How to update a node in a container/ }),
    ).toHaveAttribute("href", NODE_IMAGE_UPDATE_URL);

    await user.click(within(notice).getByText("Show the commands"));
    const line = "HALVOD_IMAGE=ghcr.io/halvo-dev/halvod:1.2.3@sha256:<digest>";
    await waitFor(() => expect(within(notice).getByTestId("image-line")).toHaveTextContent(line));
    await user.click(within(notice).getByRole("button", { name: "Copy the line" }));
    expect(await navigator.clipboard.readText()).toBe(line);
    await user.click(within(notice).getByRole("button", { name: "Copy the commands" }));
    expect(await navigator.clipboard.readText()).toBe("docker compose pull\ndocker compose up -d");
    expect(within(notice).getAllByText("Copied").length).toBeGreaterThan(0);
  });

  // Task: TASK-0685 AC-02
  it("names no version to someone who may not read updates", async () => {
    signIn(makeUser({ root_admin: false }), [
      { permission: "admin.nodes.read", scope: { all: true, node_ids: [] } },
    ]);
    serve();
    let read = false;
    network.use(
      onGet("/api/application/updates", () => {
        read = true;
        return json(OVERVIEW);
      }),
    );
    renderApp(`/admin/nodes/${IMAGE}`);
    expect(await screen.findByText("This node runs as a Docker image")).toBeVisible();
    expect(screen.getByTestId("image-line")).toHaveTextContent(
      "HALVOD_IMAGE=ghcr.io/halvo-dev/halvod:<version>@sha256:<digest>",
    );
    expect(read).toBe(false);
    expect(daemonImageLine("1.0.0-beta.2")).toBe(
      "HALVOD_IMAGE=ghcr.io/halvo-dev/halvod:1.0.0-beta.2@sha256:<digest>",
    );
  });

  // Task: TASK-0685 AC-02
  it("shows the lines of the operator guide", () => {
    const guide = readFileSync(
      join(import.meta.dirname, "../../../../../docs/operator/docker-daemon.md"),
      "utf8",
    ).replace(/ +# not for an image from an archive$/m, "");
    expect(guide).toContain(`# .env: ${daemonImageLine(undefined)}\n${DAEMON_IMAGE_COMMANDS}\n`);
  });

  // Task: TASK-0685 AC-01, AC-02
  it.each(["native", null, "absent"] as const)(
    "says nothing for a node whose deployment is %s",
    async (deployment) => {
      signIn();
      serve(deployment);
      const { container } = renderApp(`/admin/nodes/${IMAGE}`);
      // The refused run still says why.
      expect(await screen.findByText("Self-update turned off on this node")).toBeVisible();
      expect(callout(container)).toBeNull();
    },
  );

  // Task: TASK-0685 AC-02
  it("offers no update on the Updates page and names the commands instead", async () => {
    signIn();
    serveAuthState(makeAuthState({ sudo_until: new Date(Date.now() + 600_000).toISOString() }));
    serve();
    let sent: readonly string[] = [];
    network.use(
      onPost("/api/application/updates/nodes", async ({ request }) => {
        sent = (await request.json()).node_ids;
        return json({ data: [makeUpdateRun({ target: "node", node_id: NATIVE })] }, 202);
      }),
    );
    const { container, user } = renderApp("/admin/updates");
    const row = await waitFor(() => {
      const element = container.querySelector<HTMLElement>(`[data-node-update="${IMAGE}"]`);
      expect(element?.querySelector('[data-deployment="image"]')).toHaveTextContent("Docker image");
      return element as HTMLElement;
    });
    expect(within(row).queryByRole("checkbox")).toBeNull();
    expect(within(row).queryByText("Self-update off")).toBeNull();
    expect(within(row).queryByRole("button", { name: "Offer the update again" })).toBeNull();
    expect(within(row).getByRole("link", { name: "Commands for node-1" })).toHaveAttribute(
      "href",
      `/admin/nodes/${IMAGE}`,
    );
    // The other node is updated as before, alone.
    await user.click(screen.getByRole("checkbox", { name: "node-2" }));
    await user.click(screen.getByRole("button", { name: /Update the chosen nodes to/ }));
    await user.click(await screen.findByRole("button", { name: "Update the nodes" }));
    await waitFor(() => expect(sent).toEqual([NATIVE]));
  });

  // Task: TASK-0685 AC-02
  it("explains a refused run by the image and leaves the node card quiet", async () => {
    signIn();
    serve();
    network.use(onGet("/api/application/updates/runs/{run_id}", () => json(refusedRun)));
    const { container, unmount } = renderApp(`/admin/updates/runs/${RUN}`);
    expect(await screen.findByText("This node runs as a Docker image")).toBeVisible();
    expect(container.querySelector('[data-outcome="self-update-off"]')).toBeNull();
    unmount();

    renderApp("/admin/nodes");
    expect(await screen.findByRole("link", { name: "node-1" })).toBeVisible();
    expect(screen.queryByText("Self-update turned off on this node.")).toBeNull();
  });
});
