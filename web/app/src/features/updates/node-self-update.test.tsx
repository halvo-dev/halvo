// TASK-0327: a node whose daemon turns self-update off (HALVOD_SELF_UPDATE=
// disabled) refuses node updates with feature_unavailable. The Updates page,
// the run page, the node page and the node cards show the compact state with
// the manual-update link, and the node's update box is disabled with that
// reason instead of failing after a click.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import {
  isSelfUpdateOffRun,
  NODE_MANUAL_UPDATE_URL,
  nodeSelfUpdateOff,
} from "@/features/updates/update-model";
import { makeNode, makeResourceNode, makeUser } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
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

const NODE_ID = "node_01jd0000000000000000000001";
const REFUSED_RUN_ID = "upd_01jd0000000000000000000009";

const refusedRun = makeUpdateRun({
  id: REFUSED_RUN_ID,
  target: "node",
  node_id: NODE_ID,
  from_version: "1.0.0",
  to_version: "1.1.0",
  state: "failed",
  step: "fetch",
  failed_step: "fetch",
  error_code: "feature_unavailable",
  detail:
    "self-update is disabled on this node (HALVOD_SELF_UPDATE=disabled); update its packages by hand",
});

const OVERVIEW = makeUpdateOverview({
  available: makeRelease(),
  preflight: {
    ok: true,
    checked_at: "2026-11-25T06:00:00Z",
    checks: [{ check: "artifact", status: "ok", detail: "" }],
  },
  runs: [refusedRun],
  nodes: [
    makeNodeUpdateState({ version: "1.0.0", run: refusedRun }),
    makeNodeUpdateState({
      node_id: "node_01jd0000000000000000000002",
      name: "node-2",
      version: "1.0.0",
    }),
  ],
});

function serveOverview() {
  network.use(onGet("/api/application/updates", () => json(OVERVIEW)));
}

describe("self-update turned off on a node (TASK-0327)", () => {
  // Task: TASK-0327 AC-01
  it("reads the state only from a node run the daemon refused with feature_unavailable", () => {
    expect(isSelfUpdateOffRun(refusedRun)).toBe(true);
    expect(nodeSelfUpdateOff({ run: refusedRun })).toBe(true);
    expect(nodeSelfUpdateOff({ run: null })).toBe(false);
    expect(isSelfUpdateOffRun({ ...refusedRun, error_code: "update_state_failed" })).toBe(false);
    expect(isSelfUpdateOffRun({ ...refusedRun, target: "panel" })).toBe(false);
    expect(isSelfUpdateOffRun({ ...refusedRun, state: "rolled_back" })).toBe(false);
  });

  // Task: TASK-0327 AC-01
  // Task: TASK-0327 AC-02
  it("disables the node's update box with the reason and links the manual update", async () => {
    signIn();
    serveAuthState(makeAuthState({ sudo_until: new Date(Date.now() + 600_000).toISOString() }));
    serveOverview();
    const { container, user } = renderApp("/admin/updates");
    const box = await screen.findByRole("checkbox", { name: "node-1" });
    expect(box).toBeDisabled();
    expect(box).toHaveAccessibleDescription(
      "Self-update turned off on this node. Update its packages on the node itself.",
    );
    const row = container.querySelector(`[data-node-update="${NODE_ID}"]`) as HTMLElement;
    expect(within(row).getByText("Self-update off")).toBeVisible();
    // The refused run is a setting, not a failure: no failed badge, no generic problem text.
    expect(row.querySelector('[data-run-state="failed"]')).toBeNull();
    expect(screen.queryByText("This is not available yet.")).toBeNull();
    expect(within(row).getByRole("link", { name: /How to update a node by hand/ })).toHaveAttribute(
      "href",
      NODE_MANUAL_UPDATE_URL,
    );
    // The history names the same state.
    const history = container.querySelector(`[data-history="${REFUSED_RUN_ID}"]`) as HTMLElement;
    expect(within(history).getByText("Self-update turned off on this node.")).toBeVisible();
    // The other node stays selectable.
    expect(screen.getByRole("checkbox", { name: "node-2" })).toBeEnabled();

    // Turned on again: the admin offers the update again; the box is enabled and focused.
    await user.click(within(row).getByRole("button", { name: "Offer the update again" }));
    const enabled = screen.getByRole("checkbox", { name: "node-1" });
    expect(enabled).toBeEnabled();
    expect(enabled).toHaveFocus();
    expect(within(row).queryByText("Self-update off")).toBeNull();
  });

  // Task: TASK-0327 AC-01
  it("shows the refused run as the self-update state on the run page", async () => {
    signIn();
    network.use(onGet("/api/application/updates/runs/{run_id}", () => json(refusedRun)));
    const { container } = renderApp(`/admin/updates/runs/${REFUSED_RUN_ID}`);
    expect(await screen.findByText("Self-update turned off on this node")).toBeVisible();
    expect(container.querySelector('[data-outcome="self-update-off"]')).not.toBeNull();
    expect(container.querySelector('[data-outcome="failed"]')).toBeNull();
    expect(screen.getByRole("link", { name: /How to update a node by hand/ })).toBeVisible();
  });

  // Task: TASK-0327 AC-01
  it("shows the notice on the node page", async () => {
    signIn();
    serveOverview();
    serveAdminServers([]);
    network.use(onGet("/api/application/nodes/{node_id}", () => json(makeResourceNode())));
    const { container } = renderApp(`/admin/nodes/${NODE_ID}`);
    expect(await screen.findByText("Self-update turned off on this node")).toBeVisible();
    expect(container.querySelector('[data-slot="callout"][data-self-update="off"]')).not.toBeNull();
    expect(screen.getByRole("link", { name: /How to update a node by hand/ })).toBeVisible();
  });

  // Task: TASK-0327 AC-01
  it("marks the node card in the node list", async () => {
    signIn();
    serveOverview();
    network.use(
      onGet("/api/application/activity", () => json({ data: [], next_cursor: null })),
      onGet("/api/application/nodes", () =>
        json({
          data: [makeNode(), makeNode({ id: "node_01jd0000000000000000000002", name: "node-2" })],
          next_cursor: null,
        }),
      ),
    );
    const { container } = renderApp("/admin/nodes");
    expect(await screen.findByText("Self-update turned off on this node.")).toBeVisible();
    expect(container.querySelectorAll('[data-self-update="off"]')).toHaveLength(1);
  });

  // Task: TASK-0327 AC-01
  it("does not read updates on the node page without admin.updates.read", async () => {
    signIn(makeUser({ root_admin: false }), [
      { permission: "admin.nodes.manage", scope: { all: true, node_ids: [] } },
      // The panel always sends the implied read permission along (authz/admingrants.go).
      { permission: "admin.nodes.read", scope: { all: true, node_ids: [] } },
    ]);
    let read = false;
    network.use(
      onGet("/api/application/updates", () => {
        read = true;
        return json(OVERVIEW);
      }),
      onGet("/api/application/nodes/{node_id}", () => json(makeResourceNode())),
    );
    serveAdminServers([]);
    renderApp(`/admin/nodes/${NODE_ID}`);
    await waitFor(() => expect(screen.getByRole("heading", { name: "node-1" })).toBeVisible());
    expect(read).toBe(false);
    expect(screen.queryByText("Self-update turned off on this node")).toBeNull();
  });
});
