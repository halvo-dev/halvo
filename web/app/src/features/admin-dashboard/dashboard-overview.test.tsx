// The Alpenglow dashboard: the banner's wording, what is said without data or
// permission, how many nodes and servers are read, and the notices.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { eventLook } from "@/features/activity/recent-events";
import type { AdminServerListItem, Node, Schemas } from "@/lib/api";
import { mockAuditLog } from "@/mocks/activity-webhooks";
import { makeResourceNode, makeServer, makeUser } from "@/mocks/fixtures";
import { json, onGet, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

type Dashboard = Schemas["AdminDashboard"];

const counts = (total: number, running: number): Schemas["ServerStateCounts"] => ({
  total,
  running,
  starting: 0,
  stopping: 0,
  offline: total - running,
  unknown: 0,
  installing: 0,
  suspended: 0,
});

/** Every widget, and nothing wrong. */
const CALM: Dashboard = {
  panel_version: "1.0.0",
  help_links: [],
  nodes: { online: 1, total: 1 },
  servers: counts(1, 1),
  users: { total: 1, suspended: 0 },
  health: { status: "ok", failed_count: 0, stale: false },
  admins_without_mfa: 0,
  onboarding_nodes: false,
  onboarding_eggs: false,
  onboarding_backup_target: false,
  onboarding_mail: false,
};

const nodeId = (index: number) => `node_01jd00000000000000000000${10 + index}`;
const node = (index: number, extra: Partial<Node> = {}) =>
  makeResourceNode({ id: nodeId(index), name: `node-${index}`, status: "online", ...extra });

const sample = (cpu: number): Schemas["NodeStatsSample"] => ({
  sampled_at: new Date().toISOString(),
  cpu_usage_permille: cpu,
  memory_total_bytes: 16 * 1024 ** 3,
  memory_available_bytes: 12 * 1024 ** 3,
  data_capacity_bytes: 1,
  data_free_bytes: 1,
});

/** Serves the page and records the paths it reads. */
function serve(
  dashboard: Dashboard,
  {
    nodes = [node(1)],
    samples = [sample(1000)],
    servers = [],
  }: {
    nodes?: Node[];
    samples?: Schemas["NodeStatsSample"][];
    servers?: AdminServerListItem[];
  } = {},
): string[] {
  const asked: string[] = [];
  network.use(
    onGet("/api/application/dashboard", () => json(dashboard)),
    onGet("/api/application/nodes", () => json({ data: nodes, next_cursor: null })),
    onGet("/api/application/nodes/{node_id}/stats", ({ params }) => {
      asked.push(`stats ${params.node_id}`);
      return json({ node_id: params.node_id, samples });
    }),
    onGet("/api/application/activity", () => {
      asked.push("activity");
      return json({ data: mockAuditLog().slice(0, 4), next_cursor: null });
    }),
    onGet("/api/application/servers", ({ request }) => {
      asked.push(`servers ${new URL(request.url).search}`);
      return json({ data: servers, next_cursor: null });
    }),
    onGet("/api/application/servers/{server_id}", ({ params }) => {
      asked.push(`detail ${params.server_id}`);
      return problem("not_found");
    }),
    onGet("/api/application/servers/{server_id}/resources/history", ({ params }) => {
      asked.push(`history ${params.server_id}`);
      return problem("internal");
    }),
  );
  return asked;
}

const banner = () => document.querySelector("[data-slot=panorama-banner]") as HTMLElement;

const findBanner = async () => {
  await screen.findByRole("heading", { level: 1, name: "Network overview" });
  return banner();
};

describe("the banner's line", () => {
  it.each([
    [0, 0, 0, 0, "No servers yet", "No node yet"],
    [1, 0, 1, 1, "0 of 1 server running", "1 of 1 node online"],
    [1234, 1200, 12, 9, "1,200 of 1,234 servers running", "9 of 12 nodes online"],
  ])(
    "words %i servers and %i running, %i nodes and %i online",
    async (total, running, nodeTotal, online, servers, nodes) => {
      signIn();
      serve({
        ...CALM,
        servers: counts(total, running),
        nodes: { total: nodeTotal, online },
      });
      renderApp("/admin");
      expect(await within(await findBanner()).findByText(servers)).toBeVisible();
      expect(within(banner()).getByText(nodes)).toBeVisible();
      expect(screen.getByRole("heading", { level: 1, name: "Network overview" })).toBeVisible();
      // Nothing in these three is all right: no servers, one stopped, nodes missing.
      expect(document.querySelector("[data-dashboard-all-clear]")).toBeNull();
    },
  );

  it.each([
    [0, 0, "You have no servers yet"],
    [1, 1, "Your server is running"],
    [1, 0, "Your server is not running"],
    [1234, 1200, "1,200 of your 1,234 servers running"],
  ])("words %i own servers and %i running without admin rights", async (total, running, line) => {
    signIn(makeUser({ root_admin: false }));
    network.use(
      onGet("/api/application/dashboard", () => problem("forbidden")),
      onGet("/api/client/dashboard", () => json({ servers: counts(total, running) })),
      onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
    );
    renderApp("/admin");
    expect(await within(await findBanner()).findByText(line)).toBeVisible();
    expect(banner()).not.toHaveTextContent(/node/i);
    expect(within(banner()).queryByRole("link")).toBeNull();
    expect(document.querySelector("[data-dashboard-all-clear]")).toBeNull();
  });

  it("does not call an own server stopped when its state is unknown", async () => {
    signIn(makeUser({ root_admin: false }));
    network.use(
      onGet("/api/application/dashboard", () => problem("forbidden")),
      onGet("/api/client/dashboard", () =>
        json({ servers: { ...counts(1, 0), offline: 0, unknown: 1 } }),
      ),
      onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
    );
    renderApp("/admin");
    expect(
      await within(await findBanner()).findByText("The state of your server is unknown"),
    ).toBeVisible();
  });

  it("says nothing about own servers when their counts fail", async () => {
    signIn(makeUser({ root_admin: false }));
    network.use(
      onGet("/api/application/dashboard", () => problem("forbidden")),
      onGet("/api/client/dashboard", () => problem("internal")),
      onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
    );
    renderApp("/admin");
    expect(await screen.findByText("Your servers could not be loaded")).toBeVisible();
    await waitFor(() => expect(banner()).not.toHaveTextContent(/overview…|server/i));
  });

  it("shows the green dot only when every part is known and fine", async () => {
    signIn();
    serve(CALM);
    const first = renderApp("/admin");
    expect(await screen.findByText("1 of 1 server running")).toBeVisible();
    await waitFor(() =>
      expect(document.querySelector("[data-dashboard-all-clear]")).not.toBeNull(),
    );
    first.unmount();
    // The same page without the health widget: unknown is not fine.
    const { health: _health, ...unknown } = CALM;
    serve(unknown);
    renderApp("/admin");
    expect(await screen.findByText("1 of 1 server running")).toBeVisible();
    await screen.findByRole("img", { name: "CPU and memory usage, last hour" });
    expect(document.querySelector("[data-dashboard-all-clear]")).toBeNull();
  });

  it("leaves out the counts the caller may not read, and says that it loads", async () => {
    signIn();
    network.use(onGet("/api/application/dashboard", () => new Promise<never>(() => {})));
    const first = renderApp("/admin");
    expect(await screen.findByText("Loading the overview…")).toHaveAttribute("role", "status");
    expect(banner()).not.toHaveTextContent(/\d/);
    first.unmount();
    signIn(makeUser({ root_admin: false }), [
      { permission: "admin.nodes.read", scope: { all: true, node_ids: [] } },
    ]);
    serve({ panel_version: "1.0.0", help_links: [], nodes: { online: 1, total: 1 } });
    renderApp("/admin");
    expect(await screen.findByText("1 of 1 node online")).toBeVisible();
    expect(banner()).not.toHaveTextContent(/server/i);
    // admin.servers.create is not granted either.
    expect(within(banner()).queryByRole("link")).toBeNull();
  });
});

describe("resource usage", () => {
  it("reads six of eight nodes, says so, and one more when it is picked", async () => {
    signIn();
    const nodes = Array.from({ length: 8 }, (_, index) => node(index));
    const asked = serve({ ...CALM, nodes: { online: 8, total: 8 } }, { nodes });
    const { user } = renderApp("/admin");
    const usage = await screen.findByRole("region", { name: "Resource usage" });
    expect(await within(usage).findByText(/6 of 8 nodes/)).toBeVisible();
    const stats = () => new Set(asked.filter((entry) => entry.startsWith("stats")));
    expect(stats().size).toBe(6);
    // One core each of the six nodes' cores, not of all eight.
    const cores = (nodes[0]?.cpu_cores ?? []).reduce((n, c) => n + c.logical_cpus.length, 0);
    expect(within(usage).getByText(`6 of ${6 * cores} cores`)).toBeVisible();
    await user.selectOptions(within(usage).getByRole("combobox", { name: "Node" }), nodeId(7));
    expect(await within(usage).findByText(`1 of ${cores} cores`)).toBeVisible();
    expect(stats().size).toBe(7);
    // The table keeps the other nodes' readings.
    await user.click(screen.getByText("Show the nodes as a table"));
    const row = await screen.findByRole("row", { name: /node-0/ });
    expect(row).not.toHaveTextContent("No data");
  });

  it("gives the reason and the last reading with its age instead of an empty chart", async () => {
    signIn();
    const now = Date.now();
    const base = node(1);
    const usage = base.usage == null ? null : { ...base.usage };
    if (usage !== null) usage.sampled_at = new Date(now - 14 * 60_000).toISOString();
    serve(CALM, { nodes: [{ ...base, usage }], samples: [] });
    renderApp("/admin");
    const region = await screen.findByRole("region", { name: "Resource usage" });
    expect(await within(region).findByText("No samples in this range yet.")).toBeVisible();
    expect(within(region).queryByRole("img")).toBeNull();
    expect(region.querySelector("[data-usage-base=cpu]")).toHaveTextContent("CPU · No reading");
    expect(region.querySelector("[data-usage-base=memory]")).toHaveTextContent(
      /last reading 14 min\. ago/,
    );
  });

  it("names a node without samples only once its answer is there", async () => {
    signIn();
    let answer = () => {};
    const late = new Promise<void>((resolve) => {
      answer = resolve;
    });
    serve({ ...CALM, nodes: { online: 2, total: 2 } }, { nodes: [node(1), node(2)] });
    network.use(
      onGet("/api/application/nodes/{node_id}/stats", async ({ params }) => {
        const empty = params.node_id === nodeId(2);
        if (empty) await late;
        return json({ node_id: params.node_id, samples: empty ? [] : [sample(1000)] });
      }),
    );
    renderApp("/admin");
    const usage = await screen.findByRole("region", { name: "Resource usage" });
    expect(await within(usage).findByRole("img")).toBeVisible();
    expect(usage).not.toHaveTextContent("No usable samples");
    answer();
    expect(await within(usage).findByText("No usable samples: node-2")).toBeVisible();
  });

  it("leaves the usage out without the permission and asks for nothing", async () => {
    signIn(makeUser({ root_admin: false }), [
      { permission: "admin.users.read", scope: { all: true, node_ids: [] } },
    ]);
    const asked = serve({
      panel_version: "1.0.0",
      help_links: [],
      users: { total: 2, suspended: 0 },
    });
    renderApp("/admin");
    expect(await screen.findByRole("region", { name: "Users" })).toBeVisible();
    expect(screen.queryByRole("region", { name: "Resource usage" })).toBeNull();
    expect(screen.queryByText(/do not have permission/)).toBeNull();
    expect(screen.queryByRole("region", { name: "Recent activity" })).toBeNull();
    expect(screen.queryByRole("region", { name: "Nodes" })).toBeNull();
    expect(screen.queryByRole("region", { name: "Servers" })).toBeNull();
    expect(asked).toEqual([]);
  });

  it("puts the activity beside the servers when there is no usage", async () => {
    signIn(makeUser({ root_admin: false }), [
      { permission: "admin.audit.read", scope: { all: true, node_ids: [] } },
    ]);
    serve({ panel_version: "1.0.0", help_links: [] });
    network.use(onGet("/api/client/dashboard", () => json({ servers: counts(3, 2) })));
    renderApp("/admin");
    const activity = await screen.findByRole("region", { name: "Recent activity" });
    const servers = screen.getByRole("region", { name: "Your servers" });
    expect(screen.queryByRole("region", { name: "Resource usage" })).toBeNull();
    expect(await within(servers).findByText("3")).toBeVisible();
    // Their banner is about the network they administer, not about their own servers.
    expect(banner()).not.toHaveTextContent(/server/i);
    // Not a full row of its own: that would leave the place beside the activity empty.
    expect(servers.className).not.toMatch(/col-span-full|row-start/);
    expect(
      servers.compareDocumentPosition(activity) & window.Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
  });
});

describe("the page while it loads", () => {
  const loading = () => document.querySelector("[data-dashboard=loading]") as HTMLElement;
  const titles = () => [...loading().querySelectorAll("h2")].map((title) => title.textContent);

  it("keeps the place of usage, servers and activity, and of no notice", async () => {
    signIn();
    network.use(onGet("/api/application/dashboard", () => new Promise<never>(() => {})));
    renderApp("/admin");
    expect(await screen.findByText("Loading the dashboard…")).toHaveAttribute("role", "status");
    expect(loading()).toHaveAttribute("aria-busy", "true");
    expect(titles()).toEqual(["Resource usage", "Servers", "Recent activity"]);
    // Placeholders only: nothing in them for a screen reader or the keyboard.
    expect(within(loading()).queryByRole("region")).toBeNull();
    expect(loading().querySelector("a, button, select, input")).toBeNull();
  });

  it("promises only their own servers to somebody without admin rights", async () => {
    signIn(makeUser({ root_admin: false }));
    network.use(onGet("/api/application/dashboard", () => new Promise<never>(() => {})));
    renderApp("/admin");
    await screen.findByText("Loading the dashboard…");
    expect(titles()).toEqual(["Your servers"]);
  });
});

describe("the five servers", () => {
  const item = (index: number): AdminServerListItem => ({
    id: `srv_01jd00000000000000000000${10 + index}`,
    name: `Server ${index}`,
    node_id: nodeId(1),
    owner_id: "usr_01jd0000000000000000000001",
    external_id: null,
    primary_allocation: null,
    runtime_state: "running",
    suspended: false,
    deletion_state: null,
  });

  it("reads one history per row, never the server detail, and shows no value as a dash", async () => {
    signIn();
    const asked = serve(
      { ...CALM, servers: counts(7, 7) },
      { servers: Array.from({ length: 5 }, (_, index) => item(index)) },
    );
    renderApp("/admin");
    const table = await screen.findByRole("table", { name: "Servers" });
    const row = within(table).getByRole("row", { name: /Server 0/ });
    await waitFor(() => expect(row).toHaveTextContent("Resource usage could not be loaded."));
    for (const cell of row.querySelectorAll("[data-usage]")) {
      expect(cell).toHaveTextContent("—");
      expect(cell).not.toHaveTextContent("0");
    }
    expect(asked.filter((entry) => entry.startsWith("servers"))).toEqual(["servers ?limit=5"]);
    expect(asked.filter((entry) => entry.startsWith("history"))).toHaveLength(5);
    expect(asked.filter((entry) => entry.startsWith("detail"))).toEqual([]);
    const panel = screen.getByRole("region", { name: "Servers" });
    expect(panel.querySelector("[data-slot=count-badge]")).toHaveTextContent("7");
    expect(within(panel).getByRole("list", { name: "Server states" })).toHaveTextContent(
      /^Running7$/,
    );
    expect(within(panel).getByRole("link", { name: "View all: Servers" })).toHaveAttribute(
      "href",
      "/admin/servers",
    );
  });

  it("shows the caller's own servers from the one client list without admin rights", async () => {
    signIn(makeUser({ root_admin: false }));
    const asked = serve(CALM);
    network.use(
      onGet("/api/application/dashboard", () => problem("forbidden")),
      onGet("/api/client/dashboard", () => json({ servers: counts(1, 1) })),
      onGet("/api/client/servers", () =>
        json({
          data: [makeServer({ name: "Mine", runtime_state: "running" })],
          next_cursor: null,
        }),
      ),
    );
    renderApp("/admin");
    const panel = await screen.findByRole("region", { name: "Your servers" });
    expect(await within(panel).findByRole("link", { name: "Mine" })).toBeVisible();
    expect(within(panel).getByRole("list", { name: "Server states" })).toHaveTextContent(
      /^Running1$/,
    );
    // Nothing about nodes for somebody who administers nothing.
    expect(screen.queryByRole("region", { name: "Resource usage" })).toBeNull();
    expect(asked).toEqual([]);
  });
});

describe("the states in the head of the servers", () => {
  const item = (
    index: number,
    state: AdminServerListItem["runtime_state"],
  ): AdminServerListItem => ({
    id: `srv_01jd00000000000000000000${10 + index}`,
    name: `Server ${index}`,
    node_id: nodeId(1),
    owner_id: "usr_01jd0000000000000000000001",
    external_id: null,
    primary_allocation: null,
    runtime_state: state,
    suspended: false,
    deletion_state: null,
  });

  it("counts the rows when every server is in the table, so the panel never contradicts itself", async () => {
    signIn();
    // The panel knows an install that the admin list does not: its row says "Offline".
    serve(
      { ...CALM, servers: { ...counts(2, 1), offline: 0, installing: 1 } },
      { servers: [item(0, "running"), item(1, "offline")] },
    );
    renderApp("/admin");
    const panel = await screen.findByRole("region", { name: "Servers" });
    const states = await within(panel).findByRole("list", { name: "Server states" });
    expect(states).toHaveTextContent(/^Running1Offline1$/);
    expect(panel).not.toHaveTextContent("Installing");
  });

  it("shows no state without a server", async () => {
    signIn();
    serve({ ...CALM, servers: counts(0, 0) });
    renderApp("/admin");
    const panel = await screen.findByRole("region", { name: "Servers" });
    expect(await within(panel).findByText("No servers yet")).toBeVisible();
    expect(within(panel).queryByRole("list", { name: "Server states" })).toBeNull();
  });
});

describe("the last line of the page", () => {
  it("names failed checks and suspended users, and opens the nodes under it", async () => {
    signIn();
    serve({
      ...CALM,
      health: { status: "failed", failed_count: 2, stale: true },
      users: { total: 12, suspended: 3 },
    });
    const { user } = renderApp("/admin");
    const health = await screen.findByRole("region", { name: "Health" });
    expect(health).toHaveTextContent("2 checks failed");
    expect(health).toHaveTextContent("The results are older than 15 minutes.");
    expect(within(health).getByRole("link", { name: "Details: Health" })).toHaveAttribute(
      "href",
      "/admin/health",
    );
    expect(screen.getByRole("region", { name: "Users" })).toHaveTextContent("Users123 suspended");
    const toggle = await screen.findByRole("button", { name: "Show the nodes as a table" });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("table", { name: "Nodes" })).toBeNull();
    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByRole("table", { name: "Nodes" })).toBeVisible();
  });
});

describe("the notices", () => {
  it("shows nothing when there is nothing to do", async () => {
    signIn();
    serve(CALM);
    renderApp("/admin");
    await screen.findByRole("img", { name: "CPU and memory usage, last hour" });
    expect(document.querySelector("[data-dashboard=notices]")).toBeNull();
    expect(document.querySelector("[data-incident]")).toBeNull();
  });

  it("names the failed checks first and offers only the steps the caller may take", async () => {
    signIn(makeUser({ root_admin: false }), [
      { permission: "admin.settings.manage", scope: { all: true, node_ids: [] } },
    ]);
    serve({
      panel_version: "1.0.0",
      help_links: [],
      health: { status: "failed", failed_count: 2, stale: false },
      onboarding_eggs: true,
      onboarding_mail: true,
    });
    renderApp("/admin");
    const failed = await screen.findByText("2 checks failed", { selector: "strong" });
    const eggs = document.querySelector("[data-hint=eggs]") as HTMLElement;
    const mail = document.querySelector("[data-hint=mail]") as HTMLElement;
    expect(
      failed.compareDocumentPosition(eggs) & window.Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    // Task: TASK-0660: a panel can also send through a mail service, not only by SMTP.
    expect(mail).toHaveTextContent("Until mail is set up, Halvo sends no password reset");
    expect(within(mail).getByRole("link", { name: "Set up mail" })).toHaveAttribute(
      "href",
      "/admin/settings/mail",
    );
    expect(within(eggs).queryByRole("link")).toBeNull();
    expect(screen.getByRole("heading", { level: 2, name: "Finish the setup" })).toBeVisible();
  });
});

it("tints a failed backup as a failure, not as a finished backup", () => {
  const tone = (event: string, properties = {}) => eventLook({ event, properties }).tone;
  expect(tone("server:backup.fail")).toBe("danger");
  expect(tone("server:backup.restore-fail")).toBe("danger");
  expect(tone("server:backup.complete")).toBe("success");
  expect(tone("server:backup.delete")).toBe("neutral");
  expect(tone("something:new")).toBe("neutral");
  expect(tone("server:install.finish", { succeeded: false })).toBe("danger");
  expect(tone("server:install.finish", { succeeded: true })).toBe("accent");
});
