// SPEC-0013 D1, D3, D28, D31, D32 (TASK-0125 AC 1): the macvlan pool on the
// node page, the network mode in the admin startup editor, the macvlan
// allocation badge, and (TASK-0106 F4) a deleted egg kept in a mount.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { AdminServer, Node, Schemas } from "@/lib/api";
import {
  makeAdminServer,
  makeEggRecord,
  makeNode,
  makeResourceNode,
  makeResourceServer,
  makeServerAllocation,
  PAPER_EGG_ID,
} from "@/mocks/fixtures";
import { json, onGet, onPatch, problem, type RequestBody } from "@/mocks/http";
import { clientServerFor } from "@/mocks/merged-server-page";
import { renderApp, signIn } from "@/test/app";
import { serveEggs } from "@/test/eggs";
import { server } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const NODE_ID = "node_01jd0000000000000000000001";
const SERVER_ID = "srv_01jd0000000000000000000001";

function serveNode(node: Node) {
  serveAdminServers([makeResourceServer()]);
  const patches: RequestBody<"/api/application/nodes/{node_id}", "patch">[] = [];
  let current = node;
  server.use(
    onGet("/api/application/nodes/{node_id}", () => json(current)),
    onPatch("/api/application/nodes/{node_id}", async ({ request }) => {
      const body = await request.json();
      patches.push(body);
      if (body.macvlan?.pool?.ip_range === "192.168.10.64/26") return problem("allocation_in_use");
      current = {
        ...current,
        settings: {
          ...(current.settings ?? {
            disk_overallocation_percent: 0,
            memory_overallocation_percent: 0,
            reserved_shared_cores: 1,
            memory_reserve_mib: 1024,
          }),
          macvlan: body.macvlan?.pool ?? null,
        },
      };
      return json(current);
    }),
  );
  return patches;
}

function poolForm(): HTMLElement {
  return screen.getByRole("form", { name: "Macvlan pool" });
}

describe("macvlan pool (D1, D32)", () => {
  // AC: SPEC-0013 AC-06
  it("checks the IPv4 values locally and sends only the pool", async () => {
    signIn();
    const patches = serveNode(makeResourceNode());
    const { user } = renderApp(`/admin/nodes/${NODE_ID}?tab=ports`);
    const subnet = await screen.findByLabelText("Subnet");
    await user.type(subnet, "192.168.10.1/24");
    await user.type(within(poolForm()).getByLabelText("Gateway"), "192.168.10.200");
    await user.type(
      within(poolForm()).getByLabelText("Address range for servers"),
      "192.168.10.128/25",
    );
    await user.click(within(poolForm()).getByRole("button", { name: "Set up the pool" }));
    await waitFor(() => expect(subnet).toHaveFocus());
    expect(subnet).toHaveAccessibleDescription(/with all host bits zero/);
    expect(within(poolForm()).getByLabelText("Gateway")).toHaveAccessibleDescription(
      /must not be inside the address range/,
    );
    expect(patches).toEqual([]);
    await user.clear(subnet);
    await user.type(subnet, "192.168.10.0/24");
    const gateway = within(poolForm()).getByLabelText("Gateway");
    await user.clear(gateway);
    await user.type(gateway, "192.168.10.1");
    expect(
      within(poolForm()).getByLabelText("Address range for servers"),
    ).toHaveAccessibleDescription(/128 addresses/);
    await user.click(within(poolForm()).getByRole("button", { name: "Set up the pool" }));
    expect(await screen.findByText("The macvlan pool was saved.")).toBeInTheDocument();
    expect(patches).toEqual([
      {
        disk_overallocation_percent: null,
        memory_overallocation_percent: null,
        reserved_shared_cores: null,
        memory_reserve_mib: null,
        macvlan: {
          pool: {
            subnet: "192.168.10.0/24",
            gateway: "192.168.10.1",
            ip_range: "192.168.10.128/25",
          },
        },
      },
    ]);
  });

  // AC: SPEC-0013 AC-06
  it("explains a refused change and removes the pool after a confirmation", async () => {
    signIn();
    const node = makeResourceNode();
    const patches = serveNode({
      ...node,
      settings: {
        ...(node.settings ?? {
          disk_overallocation_percent: 0,
          memory_overallocation_percent: 0,
          reserved_shared_cores: 1,
          memory_reserve_mib: 1024,
        }),
        macvlan: {
          subnet: "192.168.10.0/24",
          gateway: "192.168.10.1",
          ip_range: "192.168.10.128/25",
        },
      },
    });
    const { user } = renderApp(`/admin/nodes/${NODE_ID}?tab=ports`);
    const range = await screen.findByLabelText("Address range for servers");
    expect(range).toHaveValue("192.168.10.128/25");
    await user.clear(range);
    await user.type(range, "192.168.10.64/26");
    await user.click(within(poolForm()).getByRole("button", { name: "Save the pool" }));
    expect(
      await screen.findByText(/Servers use addresses that the new pool would not contain/),
    ).toBeInTheDocument();
    await user.click(within(poolForm()).getByRole("button", { name: "Remove the pool" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Remove the macvlan pool?" });
    await user.click(within(dialog).getByRole("button", { name: "Remove the pool" }));
    expect(await screen.findByText("The macvlan pool was removed.")).toBeInTheDocument();
    expect(patches.at(-1)?.macvlan).toEqual({ pool: null });
  });

  // AC: SPEC-0013 AC-06
  it("is read-only when the node locks its network settings", async () => {
    signIn();
    serveNode(makeResourceNode({ remote_settings_locked_fields: ["macvlan"] }));
    renderApp(`/admin/nodes/${NODE_ID}?tab=ports`);
    expect(
      await screen.findByText(/This node manages its network settings itself/),
    ).toBeInTheDocument();
    expect(screen.getByLabelText("Subnet")).toBeDisabled();
    expect(within(poolForm()).queryByRole("button")).toBeNull();
  });
});

function admin(overrides: Partial<AdminServer> = {}): AdminServer {
  const base = makeAdminServer();
  return makeAdminServer({
    server: { ...base.server, generation: 7, runtime_state: "offline", egg_id: PAPER_EGG_ID },
    allocations: [makeServerAllocation({ kind: "macvlan", ip: "192.168.10.130" })],
    allocation_limit: 2,
    force_outgoing_ip: false,
    custom_image: null,
    deletion: null,
    generation: 7,
    ...overrides,
  });
}

describe("network mode (D1, D3)", () => {
  const pooled: Node = makeResourceNode({
    settings: {
      disk_overallocation_percent: 0,
      memory_overallocation_percent: 0,
      reserved_shared_cores: 1,
      memory_reserve_mib: 1024,
      macvlan: {
        subnet: "192.168.10.0/24",
        gateway: "192.168.10.1",
        ip_range: "192.168.10.128/25",
      },
    },
  });
  const unpooled: Node = {
    ...pooled,
    ...(pooled.settings === undefined ? {} : { settings: { ...pooled.settings, macvlan: null } }),
  };

  function serveStartup(
    value: AdminServer,
    refuse?: Parameters<typeof problem>[0],
    node: Node | null = pooled,
  ) {
    const bodies: Schemas["AdminStartupUpdate"][] = [];
    server.use(
      onGet("/api/application/nodes/{node_id}", () =>
        node === null ? problem("internal") : json(node),
      ),
      onGet("/api/application/servers/{server_id}", () => json(value)),
      // TASK-0435: the merged server page reads the server and its ports through the client API too.
      clientServerFor(value),
      onGet("/api/client/servers/{server_id}/allocations", () => json({ data: [] })),
      onGet("/api/application/nodes/{node_id}/allocations", () =>
        json({ data: [], next_cursor: null }),
      ),
      onPatch("/api/application/servers/{server_id}/startup", async ({ request }) => {
        bodies.push(await request.json());
        if (refuse !== undefined) return problem(refuse);
        return json({
          generation: 8,
          egg_id: PAPER_EGG_ID,
          image_label: "Java 21",
          custom_image: null,
          startup_label: "Default",
          reinstall_command_id: null,
          network_mode: "macvlan" as const,
        });
      }),
    );
    serveEggs([makeEggRecord({ id: PAPER_EGG_ID })]);
    return bodies;
  }

  // AC: SPEC-0013 AC-06
  it("sends network_mode only when it changed and explains a pool that is gone by then", async () => {
    signIn();
    const bodies = serveStartup(admin(), "macvlan_unavailable");
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    const section = await screen.findByRole("region", { name: "Image and command" });
    const macvlan = await within(section).findByRole("radio", {
      name: "Macvlan: an own IPv4 address on the node's LAN",
    });
    expect(within(section).getByRole("radio", { name: /^Bridge/ })).toBeChecked();
    await user.click(macvlan);
    await user.click(screen.getByRole("button", { name: "Save startup settings" }));
    expect(
      await screen.findByText(
        "The server's node has no macvlan pool. Set up the pool on the node page first.",
      ),
    ).toBeInTheDocument();
    expect(bodies).toHaveLength(1);
    expect(bodies[0]).toMatchObject({ expected_generation: 7, network_mode: "macvlan" });
  });

  // Task: TASK-0597 AC-02
  it("leaves macvlan out on a node without a pool and says why", async () => {
    signIn();
    serveStartup(admin(), undefined, unpooled);
    renderApp(`/servers/${SERVER_ID}/startup`);
    const section = await screen.findByRole("region", { name: "Image and command" });
    expect(
      await within(section).findByText(/^Macvlan: the node has no macvlan pool/),
    ).toBeVisible();
    expect(within(section).queryByRole("radio", { name: /^Macvlan/ })).toBeNull();
  });

  // Task: TASK-0597 AC-02
  it("keeps macvlan as the current mode when the pool is gone", async () => {
    signIn();
    const base = admin();
    const current = admin({ server: { ...base.server, network_mode: "macvlan" } });
    serveStartup(current, undefined, unpooled);
    renderApp(`/servers/${SERVER_ID}/startup`);
    const macvlan = await screen.findByRole("radio", { name: /^Macvlan/ });
    expect(macvlan).toBeChecked();
    expect(screen.queryByText(/^Macvlan: the node has no macvlan pool/)).toBeNull();
  });

  // Task: TASK-0597 AC-02
  it("offers macvlan when the node cannot be read, and the panel decides", async () => {
    signIn();
    const bodies = serveStartup(admin(), "macvlan_unavailable", null);
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    await user.click(await screen.findByRole("radio", { name: /^Macvlan/ }));
    await user.click(screen.getByRole("button", { name: "Save startup settings" }));
    expect(await screen.findByText(/^The server's node has no macvlan pool/)).toBeInTheDocument();
    expect(bodies).toHaveLength(1);
  });

  // AC: SPEC-0013 AC-06
  it("warns about a forced outgoing IP and locks the mode while running", async () => {
    signIn();
    const running = admin({ force_outgoing_ip: true });
    serveStartup({ ...running, server: { ...running.server, runtime_state: "running" } });
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    const section = await screen.findByRole("region", { name: "Image and command" });
    const macvlan = await within(section).findByRole("radio", { name: /^Macvlan/ });
    expect(macvlan).toBeDisabled();
    expect(
      within(section).getByRole("group", { name: "Network mode" }),
    ).toHaveAccessibleDescription(/only while the server is offline/);
    void user;
  });

  // AC: SPEC-0013 AC-06
  it("marks a macvlan allocation", async () => {
    signIn();
    serveStartup(admin());
    renderApp(`/servers/${SERVER_ID}/network`);
    expect(await screen.findAllByText("Own LAN address (macvlan)")).not.toHaveLength(0);
  });
});

describe("mount egg restrictions (TASK-0106 F4)", () => {
  // AC: SPEC-0013 AC-06
  it("shows an egg ID the egg list no longer has as a deleted egg", async () => {
    signIn();
    server.use(
      onGet("/api/application/nodes", () => json({ data: [makeNode()], next_cursor: null })),
      onGet("/api/application/eggs", () => json({ data: [], next_cursor: null })),
      onGet("/api/application/mounts/{mount_id}", () =>
        json({
          id: "mnt_01jd0000000000000000000001",
          name: "Maps",
          description: "",
          source_path: "/srv/halvo/mounts/maps",
          target_path: "/mnt/maps",
          read_only: true,
          user_mountable: true,
          node_ids: [],
          egg_ids: ["egg_01jd0000000000000000000099"],
          created_at: "2026-11-25T08:00:00Z",
        }),
      ),
    );
    renderApp("/admin/mounts/mnt_01jd0000000000000000000001");
    const missing = await waitFor(() => {
      const element = document.querySelector(
        '[data-choice-missing="egg_01jd0000000000000000000099"]',
      );
      if (element === null) throw new Error("not yet");
      return element as HTMLElement;
    });
    expect(missing).toHaveTextContent("Deleted egg: the mount fits no server until you remove it.");
    expect(missing).toHaveTextContent("egg_01jd0000000000000000000099");
  });
});
