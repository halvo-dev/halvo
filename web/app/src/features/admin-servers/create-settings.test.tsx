// TASK-0597: the optional settings of the create form, on a panel that has
// them and on one that does not.
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Node, NodeSettings, Schemas } from "@/lib/api";
import { makeEggRecord, makePaperDefinition, makeResourceNode, makeServer } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { serveEggs } from "@/test/eggs";
import { server as network } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const SETTINGS: NodeSettings = {
  disk_overallocation_percent: 0,
  memory_overallocation_percent: 0,
  reserved_shared_cores: 1,
  memory_reserve_mib: 1024,
  crash_defaults: { enabled: true, clean_exit_is_crash: true, lock_seconds: 90, excerpt_lines: 4 },
  default_network: { mode: "bridge" },
};
const NODE = makeResourceNode({
  tags: ["eu"],
  settings: SETTINGS,
  host_network_allowed: false,
  custom_networks: [
    { name: "lan", driver: "ipvlan", subnet: "10.0.0.0/24", gateway: null, ip_range: null },
  ],
});
const LINE =
  "./run {{var.SERVER_JARFILE}} {{var.RCON_PASSWORD}} {{server.memory_mib}} {{server.id}}";

function serve({ shell = false, node = NODE }: { shell?: boolean; node?: Node } = {}) {
  serveAdminServers([]);
  const definition = makePaperDefinition();
  serveEggs([
    makeEggRecord({
      definition: shell
        ? { ...definition, startup_mode: "shell", startup: [{ label: "Default", argv: [LINE] }] }
        : definition,
    }),
  ]);
  const bodies: Schemas["ServerCreateRequest"][] = [];
  network.use(
    onGet("/api/application/nodes", () => json({ data: [node], next_cursor: null })),
    onGet("/api/application/nodes/{node_id}", () => json(node)),
    onPost("/api/application/servers", async ({ request }) => {
      bodies.push(await request.json());
      return problem("node_full");
    }),
    onGet("/api/client/servers/{server_id}", () => json(makeServer())),
  );
  return bodies;
}

type User = ReturnType<typeof renderApp>["user"];
async function fillBasics(user: User) {
  await user.type(await screen.findByLabelText("Name"), "Lobby");
  await user.selectOptions(screen.getByLabelText("Node"), "node-1");
  const eula = await screen.findByRole("switch", { name: "Accept EULA" });
  await user.click(eula);
}
const more = () =>
  within(screen.getByText("More settings").closest("details") as HTMLDetailsElement);
const create = (user: User) => user.click(screen.getByRole("button", { name: "Create server" }));

beforeEach(() => {
  signIn();
});
afterEach(() => {
  vi.restoreAllMocks();
});

describe("more settings of a new server", () => {
  // Task: TASK-0708 AC-01
  it("shows every setting of the panel, and sends the plain ones", async () => {
    const bodies = serve({ shell: true });
    const { user } = renderApp("/admin/servers/new");
    await fillBasics(user);
    const group = more();
    expect(screen.getByText("More settings").closest("details")).not.toHaveAttribute("open");
    for (const label of ["Time zone", "Seconds between two crashes"]) {
      expect(group.getByLabelText(label)).toBeInTheDocument();
    }
    expect(group.getByRole("group", { name: "Network mode", hidden: true })).toBeInTheDocument();
    expect(group.getByLabelText("A command for this server only")).toBeInTheDocument();

    await user.click(screen.getByText("More settings"));
    await user.type(group.getByLabelText("Description"), "For events");
    await user.type(group.getByLabelText("External ID"), "crm-1");
    await user.click(group.getByLabelText("Start the server when it is ready"));
    await user.click(group.getByLabelText("Force the outgoing IP"));
    await user.click(screen.getByText("Limits"));
    await user.type(screen.getByLabelText("Allocation limit for the owner"), "3");
    await create(user);
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toMatchObject({
      description: "For events",
      external_id: "crm-1",
      start_on_completion: true,
      force_outgoing_ip: true,
      allocation_limit: 3,
    });
  });

  // Task: TASK-0597 AC-02
  it("sends none of the settings when nothing was changed", async () => {
    const bodies = serve();
    const { user } = renderApp("/admin/servers/new");
    await fillBasics(user);
    await create(user);
    await waitFor(() => expect(bodies).toHaveLength(1));
    for (const field of [
      "description",
      "external_id",
      "start_on_completion",
      "force_outgoing_ip",
      "allocation_limit",
      "startup_command",
      "crash_overrides",
      "autostart",
      "timezone",
      "network_mode",
      "network_name",
      "oom_killer",
    ]) {
      expect(bodies[0], field).not.toHaveProperty(field);
    }
  });

  // Task: TASK-0597 AC-02
  it("shows the node's defaults, opens on an error and sends what was changed", async () => {
    const bodies = serve();
    const { user } = renderApp("/admin/servers/new");
    await fillBasics(user);
    const group = more();
    const lock = group.getByLabelText("Seconds between two crashes");
    await waitFor(() => expect(lock).toHaveAccessibleDescription(/currently 90\./));
    expect(group.getByLabelText("The default of the node (currently Bridge)")).toBeChecked();

    await user.click(screen.getByText("More settings"));
    await user.type(lock, "9999");
    await user.click(screen.getByText("More settings"));
    await create(user);
    await waitFor(() => expect(lock).toHaveFocus());
    expect(screen.getByText("More settings").closest("details")).toHaveAttribute("open");
    expect(bodies).toEqual([]);

    await user.clear(lock);
    await user.type(lock, "0");
    await user.selectOptions(group.getByLabelText("Exit code 0 counts as a crash"), "Off");
    await user.click(group.getByLabelText("Start again after the node restarts"));
    // The operator has not allowed the host network; the reason stands there.
    expect(group.queryByRole("radio", { name: /^Host/ })).toBeNull();
    expect(group.getByText(/^Host: the operator of the node has to allow it/)).toBeInTheDocument();
    await user.click(group.getByLabelText("Custom: a Docker network of the node"));
    // An ipvlan network brings an address of its own: no host port, no forced IP.
    expect(screen.getByLabelText("Host port")).toBeDisabled();
    expect(group.getByLabelText("Force the outgoing IP")).toBeDisabled();
    await create(user);
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toMatchObject({
      crash_overrides: { lock_seconds: 0, clean_exit_is_crash: false },
      autostart: false,
      network_mode: "custom",
      network_name: "lan",
    });
    expect(bodies[0]).not.toHaveProperty("allocations");
  });

  // Task: TASK-0731 AC-01, AC-02
  it("names the rootless Docker of the node, and sends no forced outgoing IP to it", async () => {
    const rootless = makeResourceNode({
      id: "node_01jd0000000000000000000002",
      name: "node-2",
      settings: SETTINGS,
      docker_mode: "rootless",
      host_network_allowed: false,
      custom_networks: [],
    });
    const bodies = serve();
    const nodes = [NODE, rootless];
    network.use(
      onGet("/api/application/nodes", () => json({ data: nodes, next_cursor: null })),
      onGet("/api/application/nodes/{node_id}", ({ params }) =>
        json(nodes.find((node) => node.id === params.node_id) ?? NODE),
      ),
    );
    const { user } = renderApp("/admin/servers/new");
    await fillBasics(user);
    const group = more();
    await user.click(screen.getByText("More settings"));
    const force = group.getByLabelText("Force the outgoing IP");
    await user.click(force);
    expect(force).toBeChecked();
    // Chosen for the first node, not possible on the second.
    await user.selectOptions(screen.getByLabelText("Node"), "node-2");
    await waitFor(() => expect(force).toBeDisabled());
    expect(force).not.toBeChecked();
    expect(force).toHaveAccessibleDescription(
      "Not available on this node, because its Docker runs without root rights.",
    );
    expect(
      group.getByText("Custom network: Docker runs without root rights on this node."),
    ).toBeInTheDocument();
    await create(user);
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toMatchObject({ node_id: rootless.id });
    expect(bodies[0]).not.toHaveProperty("force_outgoing_ip");
  });

  // Task: TASK-0597 AC-01
  it("offers a command of its own only for an egg in shell mode, with the preview", async () => {
    const bodies = serve({ shell: true });
    const { user } = renderApp("/admin/servers/new");
    await fillBasics(user);
    await user.click(screen.getByText("More settings"));
    const preview = () => document.querySelector("[data-command-preview]")?.textContent;
    // The server has no ID yet, and a hidden value never shows.
    expect(preview()).toBe("./run server.jar [redacted] 1024 {{server.id}}");
    const ram = screen.getByLabelText("RAM (container, MiB)");
    await user.clear(ram);
    await user.type(ram, "2048");
    expect(preview()).toBe("./run server.jar [redacted] 2048 {{server.id}}");
    await user.click(more().getByLabelText("A command for this server only"));
    const line = more().getByLabelText("Command line");
    await user.clear(line);
    await create(user);
    await waitFor(() => expect(line).toHaveFocus());
    expect(line).toHaveAccessibleDescription(/Enter a command/);
    await user.type(line, "./own");
    await create(user);
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toMatchObject({ startup_command: "./own" });
  });

  // Task: TASK-0597 AC-02
  it("takes several port ranges for an automatic placement", async () => {
    const bodies = serve();
    const { user } = renderApp("/admin/servers/new");
    await fillBasics(user);
    await user.click(screen.getByLabelText("Automatically on a node with matching tags"));
    await user.type(screen.getByLabelText("Node tags (separated by commas)"), "eu");
    await user.type(screen.getByLabelText("From port"), "25000");
    await user.type(screen.getByLabelText("To port"), "25100");
    await user.click(screen.getByRole("button", { name: "Add port range" }));
    const second = await screen.findByLabelText("From port: range 2");
    await waitFor(() => expect(second).toHaveFocus());
    await user.type(second, "30000");
    await create(user);
    await waitFor(() => expect(second).toHaveAttribute("aria-invalid", "true"));
    expect(screen.getByLabelText("From port")).toHaveAttribute("aria-invalid", "false");
    await user.type(screen.getByLabelText("To port: range 2"), "30010");
    await create(user);
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.deploy).toEqual({
      tags: ["eu"],
      port_ranges: [
        { start: 25_000, end: 25_100 },
        { start: 30_000, end: 30_010 },
      ],
    });
    await user.click(screen.getByRole("button", { name: "Remove: range 2" }));
    await create(user);
    await waitFor(() => expect(bodies).toHaveLength(2));
    expect(bodies[1]?.deploy).toEqual({ tags: ["eu"], port_range: { start: 25_000, end: 25_100 } });
  });

  // Task: TASK-0708 AC-02
  it("says before the save what an older node cannot apply, and creates without it", async () => {
    const old = makeResourceNode({ name: "old", settings: SETTINGS });
    const newer = makeResourceNode({
      id: "node_01jd0000000000000000000002",
      name: "newer",
      settings: SETTINGS,
      host_network_allowed: false,
      custom_networks: [],
    });
    const bodies = serve();
    network.use(
      onGet("/api/application/nodes", () => json({ data: [old, newer], next_cursor: null })),
      onGet("/api/application/nodes/{node_id}", ({ params }) =>
        json(params.node_id === old.id ? old : newer),
      ),
    );
    const { user } = renderApp("/admin/servers/new");
    await user.type(await screen.findByLabelText("Name"), "Lobby");
    const nodes = screen.getByLabelText("Node");
    await user.selectOptions(nodes, "newer");
    await user.click(await screen.findByRole("switch", { name: "Accept EULA" }));
    await user.click(screen.getByText("More settings"));
    const lock = more().getByLabelText("Seconds between two crashes");
    await waitFor(() => expect(lock).not.toHaveAttribute("readonly"));
    await user.type(lock, "120");
    await user.click(more().getByLabelText("Start again after the node restarts"));

    await user.selectOptions(nodes, "old");
    await waitFor(() => expect(lock).toHaveAttribute("readonly"));
    const reason = /daemon of this node is too old for this setting\. Update the node to use it\./;
    expect(lock).toHaveAccessibleDescription(reason);
    expect(more().getByLabelText("Time zone")).toHaveAccessibleDescription(reason);
    await create(user);
    await waitFor(() => expect(lock).toHaveFocus());
    expect(lock).toHaveAccessibleDescription(/Use the default, or select another node\./);
    const again = more().getByLabelText("Start again after the node restarts");
    expect(again).toHaveAttribute("aria-invalid", "true");
    expect(bodies).toEqual([]);

    // The way back is open: the defaults of the node, and the start after its restart.
    await user.click(more().getByRole("button", { name: "Use the node's crash settings" }));
    await user.click(again);
    expect(again).toBeChecked();
    expect(again).toHaveAttribute("aria-disabled", "true");
    await user.click(again);
    expect(again).toBeChecked();
    await create(user);
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).not.toHaveProperty("crash_overrides");
    expect(bodies[0]).not.toHaveProperty("autostart");
  });
});
