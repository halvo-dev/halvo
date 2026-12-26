// The dashboard's real resource readings, scoped widgets and incident order.
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import type { Node } from "@/lib/api";
import { mockAuditLog } from "@/mocks/activity-webhooks";
import { makeAdminServerListItem, makeNode, makeResourceNode, makeUser } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";
import { pagedNodes } from "@/test/nodes";

const ONLINE = makeResourceNode({ name: "fra-01" });
const OFFLINE = makeNode({
  id: "node_01jd0000000000000000000002",
  name: "hel-01",
  status: "offline",
});
const CPUS = (ONLINE.cpu_cores ?? []).reduce((sum, core) => sum + core.logical_cpus.length, 0);

function serve(activity = mockAuditLog().slice(0, 5)) {
  const now = Date.now();
  network.use(
    onGet("/api/application/dashboard", () =>
      json({
        panel_version: "1.0.0",
        help_links: [],
        nodes: { online: 1, total: 2 },
        servers: {
          total: 9,
          running: 4,
          starting: 1,
          stopping: 0,
          offline: 2,
          unknown: 0,
          installing: 1,
          suspended: 1,
        },
      }),
    ),
    onGet("/api/application/nodes", () => json({ data: [ONLINE, OFFLINE], next_cursor: null })),
    onGet("/api/application/nodes/{node_id}/stats", ({ params }) =>
      json({
        node_id: params.node_id,
        samples: [
          {
            sampled_at: new Date(now - 15_000).toISOString(),
            // 38 % of the node's capacity.
            cpu_usage_permille: CPUS * 380,
            memory_total_bytes: 64 * 1024 ** 3,
            memory_available_bytes: 40 * 1024 ** 3,
            data_capacity_bytes: 1,
            data_free_bytes: 1,
          },
        ],
      }),
    ),
    onGet("/api/application/activity", () => json({ data: activity, next_cursor: null })),
  );
}

describe("/admin network overview", () => {
  it("shows node load as a keyboard-readable chart and offline measurements as a last reading", async () => {
    signIn();
    serve();
    network.use(
      onGet("/api/application/servers", () =>
        json({ data: [makeAdminServerListItem({ name: "Lobby" })], next_cursor: "more" }),
      ),
    );
    const { user } = renderApp("/admin");
    expect(await screen.findByText("1 of 2 nodes online")).toBeVisible();
    expect(screen.getByText("4 of 9 servers running")).toBeVisible();
    const resource = await screen.findByRole("region", { name: "Resource usage" });
    const chart = await within(resource).findByRole("img", {
      name: "CPU and memory usage, last hour",
    });
    chart.focus();
    await user.keyboard("{Home}");
    expect(chart).toHaveFocus();
    // CPU 38 %, and 24 of 64 GiB are 38 % too.
    expect(resource.querySelector("[data-history-readout]")).toHaveTextContent(/CPU38%Memory38%$/);
    // More servers than rows: the head gives the panel's counts, only those above zero.
    const servers = screen.getByRole("region", { name: "Servers" });
    expect(within(servers).getByText("9")).toBeVisible();
    const states = await within(servers).findByRole("list", { name: "Server states" });
    expect(
      within(states)
        .getAllByRole("listitem")
        .map((item) => item.textContent),
    ).toEqual(["Running4", "Starting or stopping1", "Installing1", "Suspended1", "Offline2"]);
    await user.click(screen.getByText("Show the nodes as a table"));
    const table = await screen.findByRole("table", { name: "Nodes" });
    const row = within(table).getByRole("row", { name: /fra-01/ });
    expect(within(row).getByText("38%")).toBeVisible();
    expect(within(row).getByText("24 GiB / 64 GiB")).toBeVisible();
    await user.selectOptions(within(resource).getByRole("combobox", { name: "Node" }), OFFLINE.id);
    expect(await within(resource).findByText("The node is offline.")).toBeVisible();
    expect(within(resource).queryByRole("img")).not.toBeInTheDocument();
    expect(within(resource).getByText(/last reading/i)).toBeVisible();
  });

  it("lists the newest audit entries and says when there are none", async () => {
    signIn();
    serve();
    const first = renderApp("/admin");
    const list = await screen.findByRole("list", { name: "Recent activity" });
    expect(within(list).getAllByRole("listitem")).toHaveLength(4);
    first.unmount();
    serve([]);
    renderApp("/admin");
    expect(await screen.findByText("No activity recorded yet.")).toBeVisible();
  });
});

describe("/admin incident and order (TASK-0434)", () => {
  const SILENT = makeNode({
    id: "node_01jd0000000000000000000002",
    name: "hel-01",
    status: "offline",
    last_seen_at: new Date(Date.now() - 14 * 60_000).toISOString(),
  });
  // SPEC-0015 D36: the panel's open window confirms the outage (TASK-0455).
  SILENT.last_outage_started_at = SILENT.last_seen_at;
  SILENT.last_outage_ended_at = null;

  function serveOutage(nodes = [ONLINE, SILENT]) {
    serve();
    network.use(
      onGet("/api/application/dashboard", () =>
        json({
          panel_version: "1.0.0",
          help_links: [{ label_key: "dashboard.help.documentation", url: "https://example.org" }],
          nodes: { online: 1, total: 2 },
          servers: {
            total: 2,
            running: 1,
            starting: 0,
            stopping: 0,
            offline: 0,
            unknown: 1,
            installing: 0,
            suspended: 0,
          },
          users: { total: 3, suspended: 0 },
          admins_without_mfa: 1,
          health: { status: "ok" as const, failed_count: 0, stale: false },
        }),
      ),
      onGet("/api/application/nodes", () => json({ data: nodes, next_cursor: null })),
      onGet("/api/application/servers", () =>
        json({
          data: [
            {
              id: "srv_01jd0000000000000000000001",
              name: "Lobby",
              node_id: SILENT.id,
              owner_id: "usr_01jd0000000000000000000001",
              external_id: null,
              primary_allocation: null,
              runtime_state: "unknown" as const,
              suspended: false,
              deletion_state: null,
            },
          ],
          next_cursor: null,
        }),
      ),
    );
  }

  // Task: TASK-0434 AC-01
  // Task: TASK-0434 AC-03
  it("puts the incident first, above the second-factor nudge, with the affected servers", async () => {
    signIn();
    serveOutage();
    renderApp("/admin");
    const incident = await waitFor(() => {
      const found = document.querySelector("[data-incident]");
      expect(found).toHaveTextContent(/Node hel-01 has not responded for 14 minutes/);
      return found as HTMLElement;
    });
    expect(within(incident).getByRole("link", { name: "Open node: hel-01" })).toHaveAttribute(
      "href",
      `/admin/nodes/${SILENT.id}`,
    );
    const affected = await within(incident).findByRole("list", { name: "Affected servers" });
    expect(within(affected).getByText("Lobby")).toBeVisible();
    const nudge = document.querySelector("[data-hint=admins-without-mfa]") as HTMLElement;
    expect(incident.compareDocumentPosition(nudge) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  // Task: TASK-0434 AC-04
  it("orders usage, servers, activity and summary facts, ending with the panel's version", async () => {
    signIn();
    serveOutage();
    renderApp("/admin");
    await screen.findByRole("list", { name: "Recent activity" });
    const order = [
      screen.getByRole("region", { name: "Resource usage" }),
      screen.getByRole("region", { name: /^Servers/ }),
      screen.getByRole("region", { name: "Recent activity" }),
      screen.getByRole("region", { name: "Health" }),
      screen.getByRole("region", { name: "Users" }),
      document.querySelector("[data-widget=version]") as HTMLElement,
    ];
    for (let index = 1; index < order.length; index += 1) {
      const before = order[index - 1] as HTMLElement;
      const after = order[index] as HTMLElement;
      expect(before.compareDocumentPosition(after) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    }
    // "About this panel" is a quiet footer line, not a card.
    const footer = (document.querySelector("[data-widget=version]") as HTMLElement).closest(
      "footer",
    );
    expect(footer).not.toBeNull();
    expect(screen.queryByRole("region", { name: "About this panel" })).toBeNull();
  });

  // Task: TASK-0434 AC-06
  it("labels loading nodes and does not show a no-data chart before they load", async () => {
    signIn();
    serve();
    network.use(onGet("/api/application/nodes", () => new Promise<never>(() => {})));
    renderApp("/admin");
    const resource = await screen.findByRole("region", { name: "Resource usage" });
    const loading = await within(resource).findByText("Loading the nodes…");
    expect(loading).toHaveAttribute("role", "status");
    expect(loading.closest("[data-usage-state=loading]")).toHaveAttribute("aria-busy", "true");
    expect(within(resource).queryByRole("img")).not.toBeInTheDocument();
  });
});

describe("/admin incident completeness (TASK-0434 review)", () => {
  const minutesAgo = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();
  const silentNode = (index: number) =>
    makeNode({
      id: `node_01jd00000000000000000000${String(50 + index).padStart(2, "0")}`,
      name: `down-${index}`,
      status: "offline",
      last_seen_at: minutesAgo(14),
      last_outage_started_at: minutesAgo(14),
      last_outage_ended_at: null,
    });
  const listItem = (id: string, nodeId: string) => ({
    id,
    name: id,
    node_id: nodeId,
    owner_id: "usr_01jd0000000000000000000001",
    external_id: null,
    primary_allocation: null,
    runtime_state: "unknown" as const,
    suspended: false,
    deletion_state: null,
  });

  function serveNodes(pages: Node[][]) {
    serve();
    network.use(
      onGet("/api/application/nodes", ({ request }) => {
        const cursor = Number(new URL(request.url).searchParams.get("cursor") ?? "0");
        return json({
          data: pages[cursor] ?? [],
          next_cursor: cursor + 1 < pages.length ? String(cursor + 1) : null,
        });
      }),
    );
  }

  async function incidentText(): Promise<HTMLElement> {
    return waitFor(() => {
      const found = document.querySelector("[data-incident]");
      expect(found).not.toBeNull();
      return found as HTMLElement;
    });
  }

  // Task: TASK-0434 AC-03
  it("finds a silent node on the second node page (25 online + 1 offline)", async () => {
    signIn();
    const online = Array.from({ length: 25 }, (_, index) =>
      makeNode({
        id: `node_01jd00000000000000000000${String(10 + index).padStart(2, "0")}`,
        name: `up-${index}`,
        status: "online",
      }),
    );
    serveNodes([online, [silentNode(1)]]);
    network.use(onGet("/api/application/servers", () => json({ data: [], next_cursor: null })));
    renderApp("/admin");
    const callout = await incidentText();
    expect(callout).toHaveTextContent("Node down-1 has not responded for 14 minutes");
  });

  // Task: TASK-0434 AC-01
  it("follows the server pages of a node and says 'at least' beyond them", async () => {
    signIn();
    const node = silentNode(1);
    serveNodes([[node]]);
    network.use(
      onGet("/api/application/servers", ({ request }) => {
        const cursor = Number(new URL(request.url).searchParams.get("cursor") ?? "0");
        const data = Array.from({ length: cursor < 3 ? 100 : 1 }, (_, index) =>
          listItem(`srv_${cursor}_${index}`, node.id),
        );
        return json({ data, next_cursor: String(cursor + 1) });
      }),
    );
    renderApp("/admin");
    const callout = await incidentText();
    await waitFor(() => expect(callout).toHaveTextContent("At least 300 servers affected:"));
  });

  // Task: TASK-0434 AC-01
  it("counts 101 servers of one node exactly", async () => {
    signIn();
    const node = silentNode(1);
    serveNodes([[node]]);
    network.use(
      onGet("/api/application/servers", ({ request }) => {
        const cursor = new URL(request.url).searchParams.get("cursor");
        const data =
          cursor === null
            ? Array.from({ length: 100 }, (_, index) => listItem(`srv_a_${index}`, node.id))
            : [listItem("srv_b_0", node.id)];
        return json({ data, next_cursor: cursor === null ? "1" : null });
      }),
    );
    renderApp("/admin");
    const callout = await incidentText();
    await waitFor(() => expect(callout).toHaveTextContent("101 servers affected:"));
    expect(callout).toHaveTextContent("and 97 more");
  });

  // Task: TASK-0434 AC-03
  it("keeps the summary with more than five silent nodes", async () => {
    signIn();
    const nodes = Array.from({ length: 6 }, (_, index) => silentNode(index));
    serveNodes([nodes]);
    network.use(
      onGet("/api/application/servers", ({ request }) => {
        const nodeId = new URL(request.url).searchParams.get("node_id") ?? "";
        return json({ data: [listItem(`srv_${nodeId}`, nodeId)], next_cursor: null });
      }),
    );
    renderApp("/admin");
    const callout = await incidentText();
    await waitFor(() => expect(callout).toHaveTextContent("6 servers affected:"));
    expect(callout).toHaveTextContent("6 nodes are not responding");
  });

  // Task: TASK-0434 AC-01
  it("does not count a node whose servers the caller may not read", async () => {
    const a = silentNode(1);
    const b = silentNode(2);
    signIn(makeUser({ root_admin: false }), [
      { permission: "admin.nodes.read", scope: { all: true, node_ids: [] } },
      { permission: "admin.servers.read", scope: { all: false, node_ids: [a.id] } },
    ]);
    serveNodes([[b]]);
    const asked: string[] = [];
    network.use(
      onGet("/api/application/servers", ({ request }) => {
        asked.push(new URL(request.url).searchParams.get("node_id") ?? "");
        return json({ data: [], next_cursor: null });
      }),
    );
    renderApp("/admin");
    const callout = await incidentText();
    await waitFor(() =>
      expect(callout).toHaveTextContent("The affected servers are not visible to you."),
    );
    expect(callout).not.toHaveTextContent("No server runs on it.");
    expect(asked).not.toContain(b.id);
  });
});

describe("/admin Nachtwache confirmation (TASK-0455 review B1)", () => {
  // Task: TASK-0455 AC-02b
  it("shows the calm note for a node offline since before the panel started", async () => {
    signIn();
    serve();
    const restarted = makeNode({
      id: "node_01jd0000000000000000000002",
      name: "hel-01",
      status: "offline",
      last_seen_at: new Date(Date.now() - 5 * 60_000).toISOString(),
      last_outage_started_at: null,
      last_outage_ended_at: null,
    });
    network.use(
      onGet("/api/application/nodes", () => json({ data: [ONLINE, restarted], next_cursor: null })),
    );
    renderApp("/admin");
    const calm = await waitFor(() => {
      const found = document.querySelector("[data-incident=calm]");
      expect(found).not.toBeNull();
      return found as HTMLElement;
    });
    expect(calm).toHaveTextContent("Node hel-01 is not reporting right now");
    expect(document.querySelector("[data-incident=node]")).toBeNull();
    expect(document.querySelector("[data-incident=recovered]")).toBeNull();
  });
});

describe("/admin reads the node list once", () => {
  it("asks for each page of nodes exactly once for the notice, the chart and the table", async () => {
    signIn();
    const cursors: (string | null)[] = [];
    const nodes = pagedNodes(cursors);
    serve();
    network.use(nodes.handler);
    renderApp("/admin");
    // The widgets that read the nodes are mounted before the first page arrives.
    expect(await screen.findByText("1 of 2 nodes online")).toBeVisible();
    expect((await screen.findAllByText("Loading the nodes…")).length).toBeGreaterThan(0);
    nodes.release();
    await waitFor(() => expect(cursors).toContain("page-3"));
    await userEvent.click(await screen.findByText("Show the nodes as a table"));
    expect(await screen.findByRole("row", { name: /node-3/ })).toBeInTheDocument();
    expect(cursors).toEqual([null, "page-2", "page-3"]);
  });
});
