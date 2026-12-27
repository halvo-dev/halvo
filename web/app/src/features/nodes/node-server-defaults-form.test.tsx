// TASK-0597 AC-02: the defaults for the servers of a node (crash settings and
// network mode), the separation of its servers on the overview, and that a
// panel without these settings shows none of the fields.
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { mockLifecycleSupport } from "@/features/admin-servers/lifecycle-support";
import type { Node, NodeSettings, Schemas } from "@/lib/api";
import * as permissions from "@/lib/permissions";
import { makeResourceNode, makeResourceServer } from "@/mocks/fixtures";
import { json, onGet, onPatch, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const NODE = "/admin/nodes/node_01jd0000000000000000000001";
const PAGE = `${NODE}?tab=settings`;
const NULLS = {
  disk_overallocation_percent: null,
  memory_overallocation_percent: null,
  reserved_shared_cores: null,
  memory_reserve_mib: null,
};
const SETTINGS: NodeSettings = {
  disk_overallocation_percent: 0,
  memory_overallocation_percent: 0,
  reserved_shared_cores: 1,
  memory_reserve_mib: 1024,
};
const NETWORKS: NonNullable<Node["custom_networks"]> = [
  { name: "proxy-net", driver: "bridge", subnet: "172.30.0.0/16", gateway: null, ip_range: null },
  { name: "lan", driver: "ipvlan", subnet: "10.0.0.0/24", gateway: null, ip_range: null },
];

function serve(
  overrides: Partial<Node> = {},
  settings: Partial<NodeSettings> = {},
  answer?: () => ReturnType<typeof problem>,
): Schemas["NodeSettingsUpdate"][] {
  const node = makeResourceNode({ ...overrides, settings: { ...SETTINGS, ...settings } });
  const bodies: Schemas["NodeSettingsUpdate"][] = [];
  serveAdminServers([makeResourceServer()]);
  network.use(
    onGet("/api/application/nodes/{node_id}", () => json(node)),
    onPatch("/api/application/nodes/{node_id}", async ({ request }) => {
      const body = await request.json();
      bodies.push(body);
      const changed = Object.fromEntries(
        Object.entries(body).filter(([, value]) => value !== null),
      );
      return answer?.() ?? json({ ...node, settings: { ...SETTINGS, ...settings, ...changed } });
    }),
  );
  return bodies;
}

function denyAllocations() {
  const real = permissions.canPerform;
  vi.spyOn(permissions, "canPerform").mockImplementation((user, permission, target) =>
    permission === "admin.servers.allocations" ? false : real(user, permission, target),
  );
}

const section = async () => within(await screen.findByRole("region", { name: "Server defaults" }));

beforeEach(() => {
  mockLifecycleSupport(true);
  signIn();
});
afterEach(() => {
  mockLifecycleSupport(false);
  vi.restoreAllMocks();
});

describe("server defaults of a node", () => {
  // Task: TASK-0597 AC-02
  it("shows the built-in values and saves the four crash settings together", async () => {
    const bodies = serve();
    const { user } = renderApp(PAGE);
    const form = await section();
    expect(form.getByRole("switch", { name: "Restart after a crash" })).toBeChecked();
    expect(form.getByRole("switch", { name: "Exit code 0 counts as a crash" })).toBeChecked();
    const lock = form.getByLabelText("Seconds between two crashes");
    expect(lock).toHaveValue("60");
    expect(form.getByLabelText("Console lines after a crash")).toHaveValue("2");
    expect(form.getByRole("radio", { name: /^Bridge/ })).toBeChecked();

    await user.clear(lock);
    await user.type(lock, "120");
    await user.click(form.getByRole("switch", { name: "Exit code 0 counts as a crash" }));
    await user.click(form.getByRole("button", { name: "Save server defaults" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({
      ...NULLS,
      crash_defaults: {
        enabled: true,
        clean_exit_is_crash: false,
        lock_seconds: 120,
        excerpt_lines: 2,
      },
    });
    expect(await form.findByText("The settings were saved.")).toBeInTheDocument();
  });

  // Task: TASK-0597 AC-02
  it("refuses values out of range at their fields and sends nothing", async () => {
    const bodies = serve();
    const { user } = renderApp(PAGE);
    const form = await section();
    const lock = form.getByLabelText("Seconds between two crashes");
    const lines = form.getByLabelText("Console lines after a crash");
    await user.clear(lock);
    await user.type(lock, "3601");
    await user.clear(lines);
    await user.type(lines, "51");
    await user.click(form.getByRole("button", { name: "Save server defaults" }));
    await waitFor(() => expect(lock).toHaveFocus());
    expect(lock).toHaveAccessibleDescription(/Enter a whole number from 0 to 3,600\./);
    expect(lines).toHaveAccessibleDescription(/Enter a whole number from 0 to 50\./);
    expect(bodies).toHaveLength(0);
  });

  // Task: TASK-0597 AC-02
  it("offers only the modes the node allows and sends the network with custom", async () => {
    const bodies = serve({ host_network_allowed: false, custom_networks: NETWORKS });
    const { user } = renderApp(PAGE);
    const form = await section();
    expect(form.queryByRole("radio", { name: /^Host/ })).not.toBeInTheDocument();
    expect(form.getByText(/^Host.*--allow-host-network/)).toBeInTheDocument();
    await user.click(form.getByRole("radio", { name: /^Custom/ }));
    await user.selectOptions(form.getByRole("combobox", { name: "Network" }), "lan");
    await user.click(form.getByRole("button", { name: "Save server defaults" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({
      ...NULLS,
      default_network: { mode: "custom", network_name: "lan" },
    });
  });

  // Task: TASK-0597 AC-02
  it("keeps host, custom and the network read-only without the allocation permission", async () => {
    denyAllocations();
    serve(
      { host_network_allowed: true, custom_networks: NETWORKS },
      { default_network: { mode: "custom", network_name: "proxy-net" } },
    );
    renderApp(PAGE);
    const form = await section();
    expect(form.getByRole("radio", { name: /^Custom/ })).toBeChecked();
    expect(form.getByRole("combobox", { name: "Network" })).toBeDisabled();
    expect(form.queryByRole("radio", { name: /^Host/ })).not.toBeInTheDocument();
    expect(form.getByRole("radio", { name: /^Bridge/ })).toBeEnabled();
  });

  // Task: TASK-0597 AC-02
  it("says when the daemon is too old and shows a refused mode at the field", async () => {
    let refusal = problem("feature_unavailable");
    serve({ host_network_allowed: true }, {}, () => refusal);
    const { user } = renderApp(PAGE);
    const form = await section();
    await user.click(form.getByRole("radio", { name: /^Host/ }));
    await user.click(form.getByRole("button", { name: "Save server defaults" }));
    expect(await form.findByText(/daemon is too old for these settings/)).toBeInTheDocument();

    refusal = problem("network_mode_unavailable");
    await user.click(form.getByRole("button", { name: "Save server defaults" }));
    const group = form.getByRole("group", { name: "Network mode of new servers" });
    await waitFor(() => expect(form.getByRole("radio", { name: /^Host/ })).toHaveFocus());
    expect(group).toHaveAccessibleDescription();
  });

  // Task: TASK-0597 AC-02
  it("cannot be changed without the permission to manage the node", async () => {
    const real = permissions.canPerform;
    vi.spyOn(permissions, "canPerform").mockImplementation((user, permission, target) =>
      permission === "admin.nodes.manage" ? false : real(user, permission, target),
    );
    serve({ host_network_allowed: true });
    renderApp(PAGE);
    const form = await section();
    expect(form.getByRole("switch", { name: "Restart after a crash" })).toBeDisabled();
    expect(form.getByLabelText("Seconds between two crashes")).toHaveAttribute("readonly");
    expect(form.getByRole("radio", { name: /^Host/ })).toBeDisabled();
    expect(form.queryByRole("button", { name: "Save server defaults" })).not.toBeInTheDocument();
  });

  // Task: TASK-0597 AC-02
  it("is not offered on a panel that does not accept the settings", async () => {
    mockLifecycleSupport(false);
    serve({ host_network_allowed: true });
    renderApp(PAGE);
    expect(await screen.findByRole("region", { name: "Container defaults" })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Server defaults" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Server defaults" })).not.toBeInTheDocument();
  });
});

describe("separation of the servers on the overview", () => {
  // Task: TASK-0597 AC-02
  it("marks reduced isolation and names the custom networks", async () => {
    serve({ reduced_isolation: true, custom_networks: NETWORKS });
    renderApp(NODE);
    const region = within(await screen.findByRole("region", { name: "Separation of the servers" }));
    expect(region.getByText("Reduced isolation")).toBeInTheDocument();
    const items = region.getAllByRole("listitem");
    expect(items).toHaveLength(2);
    expect(items[0]).toHaveTextContent("proxy-net");
    expect(items[0]).toHaveTextContent(
      "Servers in this network reach every other container in it.",
    );
  });

  // Task: TASK-0597 AC-02
  it("is absent while the node reports neither", async () => {
    serve({ custom_networks: null, host_network_allowed: null });
    renderApp(NODE);
    expect(await screen.findByRole("tab", { name: "Overview" })).toBeInTheDocument();
    await waitFor(() => expect(document.querySelector("[data-node-usage]")).not.toBeNull());
    expect(screen.queryByText("Separation of the servers")).not.toBeInTheDocument();
    expect(screen.queryByText("Reduced isolation")).not.toBeInTheDocument();
  });
});
