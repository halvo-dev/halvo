// TASK-0280: the node cards, the add dialog and the page's quiet parts.
import { screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";
import type { Node } from "@/lib/api";
import {
  makeAdminServerListItem,
  makeAllocation,
  makeEnrollment,
  makeNode,
  makeResourceNode,
} from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { deferred } from "@/test/deferred";
import { server } from "@/test/msw";

const TAG_FIELD = "Show only nodes with all of these tags";
const NOW = Date.parse("2026-11-30T20:00:00Z");

/** Samples ending at NOW, 10 s apart, at `permille` CPU (8 logical CPUs = 8000). */
function samples(permille: readonly number[]) {
  return permille.map((value, index) => ({
    sampled_at: new Date(NOW - (permille.length - 1 - index) * 10_000).toISOString(),
    cpu_usage_permille: value,
    memory_total_bytes: 16 * 1024 ** 3,
    memory_available_bytes: 4 * 1024 ** 3,
    data_capacity_bytes: 100 * 1024 ** 3,
    data_free_bytes: 25 * 1024 ** 3,
  }));
}

function serveNodes(nodes: Node[]) {
  server.use(onGet("/api/application/nodes", () => json({ data: nodes, next_cursor: null })));
}

describe("/admin/nodes cards (TASK-0280)", () => {
  beforeEach(() => {
    server.use(onGet("/api/application/activity", () => json({ data: [], next_cursor: null })));
  });

  // Task: TASK-0280 AC-01
  it("shows relief, usage bars, servers, ports, daemon, last report and the CPU line", async () => {
    signIn();
    const node = makeResourceNode({ daemon_version: "1.0.0-rc.3" });
    serveNodes([node]);
    server.use(
      onGet("/api/application/nodes/{node_id}/stats", () =>
        json({ node_id: node.id, samples: samples([800, 2400, 4000, 3200]) }),
      ),
      onGet("/api/application/servers", ({ request }) => {
        expect(new URL(request.url).searchParams.get("node_id")).toBe(node.id);
        return json({
          data: [makeAdminServerListItem(), makeAdminServerListItem()],
          next_cursor: null,
        });
      }),
      onGet("/api/application/nodes/{node_id}/allocations", ({ request }) => {
        const assigned = new URL(request.url).searchParams.get("assigned") === "true";
        const all = [1, 2, 3].map((index) =>
          makeAllocation({ id: `alc_01jd000000000000000000000${index}`, port: 25564 + index }),
        );
        return json({ data: assigned ? all.slice(0, 2) : all, next_cursor: null });
      }),
    );
    renderApp("/admin/nodes");

    const card = await screen.findByRole("article", { name: "node-1" });
    // 3200 ‰ of 8 logical CPUs = 40 %.
    await waitFor(() =>
      expect(card.querySelector("[data-usage=cpu]")).toHaveTextContent("CPU40% of 8 cores"),
    );
    const memory = card.querySelector("[data-usage=memory]") as HTMLElement;
    expect(memory).toHaveTextContent(/Memory12 GiB \/ 16 GiB · 75%/);
    const disk = card.querySelector("[data-usage=disk]") as HTMLElement;
    expect(disk).toHaveTextContent(/Data disk75 GiB \/ 100 GiB · 75%/);
    await waitFor(() =>
      expect(card.querySelector("[data-fact=servers]")).toHaveTextContent("Servers2"),
    );
    await waitFor(() =>
      expect(card.querySelector("[data-fact=allocations]")).toHaveTextContent(
        "Ports assigned2 of 3",
      ),
    );
    expect(card.querySelector("[data-fact=daemon]")).toHaveTextContent("1.0.0-rc.3");
    const seen = card.querySelector("[data-fact=seen] time");
    expect(card.querySelector("[data-fact=seen]")).toHaveTextContent("Last report");
    expect(seen).toHaveAttribute("title", expect.stringMatching(/2026/));
    const line = card.querySelector("[data-sparkline]") as HTMLElement;
    expect(line).toHaveAttribute("data-sparkline", "");
    expect(line).toHaveTextContent("1 h: peak 50%");
    expect(line.querySelectorAll("polyline")).toHaveLength(1);
  });

  // Task: TASK-0280 AC-01 (501 not_implemented is handled quietly)
  it("keeps the card when the panel has no usage history (501)", async () => {
    signIn();
    const node = makeResourceNode();
    serveNodes([node]);
    server.use(onGet("/api/application/nodes/{node_id}/stats", () => problem("not_implemented")));
    renderApp("/admin/nodes");
    const card = await screen.findByRole("article", { name: "node-1" });
    expect(await within(card).findByText("This panel keeps no usage history.")).toBeInTheDocument();
    // The usage report still fills the bars: 32 GiB total, 22 GiB available.
    expect(card.querySelector("[data-usage=memory]")).toHaveTextContent("10 GiB / 32 GiB · 31%");
    expect(card.querySelector("[data-usage=disk]")).toHaveTextContent("90 GiB / 500 GiB · 18%");
    expect(card.querySelector("[data-usage=cpu]")).toHaveTextContent("No CPU data");
    // TASK-0640 Q2: unknown is not zero, so no empty track; the known values keep their bars.
    expect(card.querySelector("[data-usage=cpu] [data-meter]")).toBeNull();
    expect(card.querySelector("[data-usage=memory] [data-meter]")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  // Task: TASK-0280 AC-03
  it("tells since when an offline node is gone and what to check", async () => {
    signIn();
    serveNodes([
      makeNode({ status: "offline", last_seen_at: "2026-11-30T18:12:00Z" }),
      makeNode({
        id: "node_01jd0000000000000000000002",
        name: "node-2",
        status: "offline",
        last_seen_at: null,
      }),
    ]);
    renderApp("/admin/nodes");
    const card = await screen.findByRole("article", { name: "node-1" });
    const attention = card.querySelector("[data-attention=offline]") as HTMLElement;
    expect(attention).toHaveTextContent(/No connection since .*2026/);
    expect(attention).toHaveTextContent("systemctl status halvod");
    expect(attention).toHaveTextContent("journalctl -u halvod.service");
    const link = within(attention).getByRole("link", { name: /Troubleshooting nodes/ });
    expect(link).toHaveAttribute(
      "href",
      expect.stringContaining("docs/operator/troubleshooting.md#nodes-and-servers"),
    );
    expect(link).toHaveAttribute("target", "_blank");
    expect(card.querySelector("[data-fact=seen] time")).toHaveAttribute(
      "datetime",
      "2026-11-30T18:12:00Z",
    );
    // An offline node has no samples: the CPU line is not drawn.
    expect(card.querySelector("[data-sparkline]")).toBeNull();
    const never = screen.getByRole("article", { name: "node-2" });
    expect(never).toHaveTextContent("The daemon has never connected");
  });

  it("keeps a healthy node quiet and labels the way back in on a problem", async () => {
    signIn();
    serveNodes([
      makeResourceNode({ userns_remap: true }),
      makeResourceNode({
        id: "node_01jd0000000000000000000002",
        name: "node-2",
        userns_remap: false,
      }),
      makeNode({ id: "node_01jd0000000000000000000003", name: "node-3", status: "offline" }),
      makeNode({
        id: "node_01jd0000000000000000000004",
        name: "node-4",
        status: "pending_enrollment",
        enrolled_at: null,
        last_seen_at: null,
      }),
    ]);
    const { user } = renderApp("/admin/nodes");
    const healthy = await screen.findByRole("article", { name: "node-1" });
    expect(healthy).not.toHaveTextContent("User namespaces");
    expect(healthy.querySelector("[data-attention]")).toBeNull();
    // TASK-0640 Q2: the action stays, in the row's menu.
    await user.click(within(healthy).getByRole("button", { name: "Actions for node-1" }));
    const menu = await screen.findByRole("menu");
    expect(within(menu).getByRole("menuitem", { name: "New enrollment token" })).toBeVisible();
    expect(within(menu).getByRole("menuitem", { name: "Ports" })).toHaveAttribute(
      "href",
      "/admin/nodes/node_01jd0000000000000000000001/allocations",
    );
    expect(within(menu).getByRole("menuitem", { name: "Settings" })).toHaveAttribute(
      "href",
      "/admin/nodes/node_01jd0000000000000000000001?tab=settings",
    );
    await user.keyboard("{Escape}");

    // Missing isolation is a fact worth a look.
    expect(
      screen.getByRole("article", { name: "node-2" }).querySelector("[data-fact=userns]"),
    ).toHaveTextContent("User namespacesNot remapped");

    for (const [name, state] of [
      ["node-3", "offline"],
      ["node-4", "pending"],
    ] as const) {
      const attention = screen
        .getByRole("article", { name })
        .querySelector(`[data-attention=${state}]`) as HTMLElement;
      expect(within(attention).getByRole("button")).toHaveTextContent("New enrollment token");
    }
  });

  // TASK-0640 Q2
  it("leads with the offline nodes, says why in one line and folds the steps", async () => {
    signIn();
    serveNodes([
      makeResourceNode(),
      makeNode({
        id: "node_01jd0000000000000000000002",
        name: "node-2",
        status: "offline",
        last_seen_at: "2026-11-30T18:12:00Z",
      }),
      makeResourceNode({ id: "node_01jd0000000000000000000003", name: "node-3" }),
      makeNode({ id: "node_01jd0000000000000000000004", name: "node-4", status: "offline" }),
    ]);
    const { user } = renderApp("/admin/nodes");
    const card = await screen.findByRole("article", { name: "node-2" });
    expect(
      screen.getAllByRole("article").map((entry) => within(entry).getByRole("heading").textContent),
    ).toEqual(["node-2", "node-4", "node-1", "node-3"]);
    expect(within(card).getByText(/^No connection since .*2026/)).toBeVisible();
    const steps = within(card).getByText("systemctl status halvod");
    expect(steps).not.toBeVisible();
    await user.click(within(card).getByText("How to fix this"));
    expect(steps).toBeVisible();
    expect(
      within(card).getByRole("button", { name: "New enrollment token for node-2" }),
    ).toBeVisible();
  });

  // TASK-0640 Q2
  it("opens the token dialog from the menu and returns the focus to it", async () => {
    signIn();
    const node = makeResourceNode();
    serveNodes([node]);
    server.use(
      onPost("/api/application/nodes/{node_id}/enrollment-token", () =>
        json(makeEnrollment(), 201),
      ),
      onGet("/api/application/nodes/{node_id}", () => json(node)),
    );
    const { user } = renderApp("/admin/nodes");
    const button = await screen.findByRole("button", { name: "Actions for node-1" });
    await user.click(button);
    await user.click(await screen.findByRole("menuitem", { name: "New enrollment token" }));
    await screen.findByRole("dialog", { name: "Enroll node-1" });
    await user.keyboard("{Escape}");
    await waitFor(() => expect(button).toHaveFocus());
  });

  // Task: TASK-0280 AC-03
  it("shows the tag filter only when a node has tags", async () => {
    signIn();
    serveNodes([makeNode()]);
    const { unmount } = renderApp("/admin/nodes");
    await screen.findByRole("article", { name: "node-1" });
    // jsdom gives <search> no role: look for its field.
    expect(screen.queryByLabelText(TAG_FIELD)).not.toBeInTheDocument();
    unmount();

    serveNodes([makeNode({ tags: ["eu-central"] })]);
    renderApp("/admin/nodes");
    // TASK-0640 Q2: the field says what a tag looks like.
    expect(await screen.findByLabelText(TAG_FIELD)).toHaveAccessibleDescription(
      "For example eu-central, nvme",
    );
  });

  // Task: TASK-0280 AC-02
  it("opens the add dialog from the header, closes it with Escape and returns the focus", async () => {
    signIn();
    serveNodes([makeNode()]);
    const { user } = renderApp("/admin/nodes");
    await screen.findByRole("article", { name: "node-1" });
    expect(screen.queryByLabelText("Public URL")).not.toBeInTheDocument();
    const add = screen.getByRole("button", { name: "Add a node" });
    await user.click(add);
    const dialog = await screen.findByRole("dialog", { name: "Add a node" });
    await waitFor(() => expect(within(dialog).getByLabelText("Name")).toHaveFocus());
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await waitFor(() => expect(add).toHaveFocus());
  });

  it("keeps the add dialog open against Cancel while the node is created", async () => {
    signIn();
    serveNodes([makeNode()]);
    const finished = deferred();
    server.use(
      onPost("/api/application/nodes", async () => {
        await finished.promise;
        return problem("internal");
      }),
    );
    try {
      const { user } = renderApp("/admin/nodes");
      await user.click(await screen.findByRole("button", { name: "Add a node" }));
      const dialog = await screen.findByRole("dialog", { name: "Add a node" });
      await user.type(within(dialog).getByLabelText("Name"), "node-9");
      await user.type(within(dialog).getByLabelText("Public URL"), "https://node-9.example.com");
      await user.click(within(dialog).getByRole("button", { name: "Create node" }));
      await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
      await user.keyboard("{Escape}");
      finished.resolve();
      expect(await within(dialog).findByRole("alert")).toBeVisible();
      await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
      await waitFor(() => expect(dialog).not.toBeInTheDocument());
    } finally {
      finished.resolve();
    }
  });

  it("offers to reset the tag filter when no node matches", async () => {
    signIn();
    server.use(
      onGet("/api/application/nodes", ({ request }) =>
        json({
          data: new URL(request.url).search.includes("tag") ? [] : [makeNode({ tags: ["eu"] })],
          next_cursor: null,
        }),
      ),
    );
    const { user } = renderApp("/admin/nodes?tags=us");
    await screen.findByText("No node carries all of these tags.");
    await user.click(screen.getByRole("button", { name: "Reset filters" }));
    expect(await screen.findByRole("article", { name: "node-1" })).toBeInTheDocument();
  });

  it("sums up the node states above one list", async () => {
    signIn();
    serveNodes([
      makeNode(),
      makeNode({ id: "node_01jd0000000000000000000002", name: "node-2" }),
      makeNode({ id: "node_01jd0000000000000000000003", name: "node-3", status: "offline" }),
      makeNode({
        id: "node_01jd0000000000000000000004",
        name: "node-4",
        status: "pending_enrollment",
        enrolled_at: null,
        last_seen_at: null,
      }),
    ]);
    renderApp("/admin/nodes");
    await screen.findByRole("article", { name: "node-4" });
    const summary = document.querySelector("[data-node-summary]") as HTMLElement;
    expect(summary).toHaveTextContent("4 nodes");
    expect(summary.querySelector("[data-count=online]")).toHaveTextContent("online2");
    expect(summary.querySelector("[data-count=offline]")).toHaveTextContent("offline1");
    expect(summary.querySelector("[data-count=pending]")).toHaveTextContent(
      "waiting for enrollment1",
    );
    expect(document.querySelectorAll("[data-node-cards] article")).toHaveLength(4);
  });

  it("lists the recent node activity in the rail", async () => {
    signIn();
    serveNodes([makeNode()]);
    server.use(
      onGet("/api/application/activity", ({ request }) => {
        const query = new URL(request.url).searchParams;
        expect(query.get("subject_type")).toBe("node");
        return json({
          data: [
            {
              id: 1,
              event: "admin:node.update" as const,
              occurred_at: "2026-11-30T19:00:00Z",
              actor: {
                kind: "user" as const,
                id: "usr_01jd0000000000000000000001",
                name: "admin",
              },
              subjects: [
                { type: "node" as const, id: "node_01jd0000000000000000000001", name: "node-1" },
              ],
              properties: {},
              ip: null,
              batch_id: null,
              reported_by_node: false,
            },
          ],
          next_cursor: null,
        });
      }),
    );
    renderApp("/admin/nodes");
    const rail = await screen.findByRole("region", { name: "Recent node activity" });
    expect(await within(rail).findByText("node-1")).toBeInTheDocument();
    expect(screen.getByRole("region", { name: "Good to know" })).toHaveTextContent(
      "A node reports every 30 seconds",
    );
  });
});
