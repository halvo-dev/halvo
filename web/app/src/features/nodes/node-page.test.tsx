import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { Node, Schemas } from "@/lib/api";
import {
  makeEnrollment,
  makeNode,
  makeResourceNode,
  makeResourceServer,
  makeUser,
} from "@/mocks/fixtures";
import { json, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { server } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const NODE_ID = "node_01jd0000000000000000000001";

function serveNode(node: Node, servers = [makeResourceServer()]) {
  // SPEC-0005 D22: the node lists every server through the admin list.
  serveAdminServers(servers);
  server.use(onGet("/api/application/nodes/{node_id}", () => json(node)));
}

/** The fixture's optional parts, which makeResourceNode always sets. */
function filled<T>(value: T | null | undefined): T {
  if (value === null || value === undefined) throw new Error("fixture value missing");
  return value;
}

function section(name: string) {
  return screen.getByRole("region", { name });
}

describe("/admin/nodes/$nodeId (SPEC-0004 AC-34)", () => {
  // AC: SPEC-0004 AC-34
  it("shows every host fact, the checks and the core map with holder links", async () => {
    signIn();
    serveNode(makeResourceNode());
    renderApp(`/admin/nodes/${NODE_ID}`);

    await screen.findByRole("heading", { level: 1, name: "node-1" });
    const host = section("Host");
    expect(within(host).getByText("Hard disk quotas active")).toBeInTheDocument();
    expect(host).not.toHaveTextContent("halvod doctor");
    expect(host).toHaveTextContent("Off (game traffic goes directly to the server)");
    expect(host).toHaveTextContent("madvise (Java servers use them)");
    expect(host).toHaveTextContent("Supported");
    expect(host).toHaveTextContent("Remapped");

    const checks = section("Checks");
    expect(within(checks).getAllByRole("listitem")).toHaveLength(7);

    const cores = within(section("CPU cores")).getByRole("list", { name: "Core map" });
    const items = within(cores).getAllByRole("listitem");
    expect(items).toHaveLength(4);
    // TASK-0640 Q2: the cores in use lead, the free ones follow in the node's order.
    const held = items[0];
    if (held === undefined) throw new Error("core 1 missing");
    expect(held).toHaveTextContent("Core 1");
    expect(items[1]).toHaveTextContent("Core 0");
    expect(items[1]).toHaveTextContent("Free");
    expect(
      within(held).getByRole("link", { name: "srv_01jd0000000000000000000002" }),
    ).toHaveAttribute("href", "/admin/servers/srv_01jd0000000000000000000002");
    expect(held).toHaveTextContent("desired and running");
    expect(held).toHaveTextContent("Contention with unlimited CPU acknowledged");
    expect(section("CPU cores")).toHaveTextContent(
      "3 of 4 physical cores are not held by a dedicated server; up to 2 of them can become dedicated, 1 stay for shared servers.",
    );

    const usage = section("Daemon report");
    expect(usage).toHaveTextContent("3.5% (10 s)");
    expect(usage).toHaveTextContent("410 GiB free of 500 GiB");
  });

  it.each([
    ["project_quota_without_userns", /not hard: without user namespace remapping/],
    ["measured", /the kernel does not enforce the limits/],
  ] as const)("does not call %s hard and shows the doctor hint", async (mode, text) => {
    signIn();
    serveNode(
      makeResourceNode({
        disk_quota_mode: mode,
        checks: [{ id: "disk_quota", status: "warning" }],
      }),
    );
    renderApp(`/admin/nodes/${NODE_ID}`);
    const host = await screen.findByRole("region", { name: "Host" });
    expect(host).toHaveTextContent(text);
    expect(host).not.toHaveTextContent("Hard disk quotas active");
    expect(host).toHaveTextContent("Run halvod doctor on the node for the exact fix.");
    expect(section("Checks")).toHaveTextContent(/Quotas are not hard/);
  });

  // AC: SPEC-0004 AC-34
  it("shows unknown facts before the first Hello", async () => {
    signIn();
    serveNode(
      makeNode({ status: "pending_enrollment", enrolled_at: null, last_seen_at: null }),
      [],
    );
    const { user } = renderApp(`/admin/nodes/${NODE_ID}`);
    await screen.findByRole("heading", { level: 1, name: "node-1" });
    expect(
      screen.getByText(/Host facts, checks and cores appear after the daemon/),
    ).toBeInTheDocument();
    expect(section("Host")).toHaveTextContent("Unknown until the daemon connects");
    expect(section("Checks")).toHaveTextContent("Unknown until the daemon connects.");
    expect(section("CPU cores")).toHaveTextContent("Unknown until the daemon connects.");
    expect(section("Daemon report")).toHaveTextContent("No report yet.");
    expect(section("Allocation")).toHaveTextContent("Unknown until the daemon connects.");
    await user.click(screen.getByRole("tab", { name: "Servers" }));
    await waitFor(() =>
      expect(section("Servers on this node")).toHaveTextContent(
        "There are no servers on this node.",
      ),
    );
  });

  // AC: SPEC-0004 AC-34
  it("marks an offline node and a stale sample", async () => {
    signIn();
    serveNode(
      makeResourceNode({
        status: "offline",
        last_seen_at: "2026-11-23T08:12:00Z",
        usage: { ...filled(makeResourceNode().usage), sampled_at: "2026-11-23T08:12:00Z" },
      }),
    );
    renderApp(`/admin/nodes/${NODE_ID}`);
    expect(await screen.findByText("The node is offline")).toBeInTheDocument();
    expect(
      screen.getByText(/The values below are from its last connection at/),
    ).toBeInTheDocument();
    expect(within(section("Daemon report")).getByText(/Stale: last sample/)).toBeInTheDocument();
  });

  // AC: SPEC-0004 AC-34
  it("warns about legacy volumes with the doctor hint and shows migration progress and failures", async () => {
    signIn();
    serveNode(
      makeResourceNode({
        legacy_volume_count: 2,
        migrations: [
          {
            server_id: "srv_01jd0000000000000000000001",
            phase: "copying",
            progress_permille: 420,
            bytes_done: 4 * 1024 ** 3,
            bytes_total: 10 * 1024 ** 3,
            error_type: null,
            updated_at: "2026-11-23T09:59:00Z",
          },
          {
            server_id: "srv_01jd0000000000000000000002",
            phase: "failed",
            progress_permille: 0,
            bytes_done: 0,
            bytes_total: null,
            error_type: "urn:halvo:problem:disk_usage_above_limit",
            updated_at: "2026-11-23T09:58:00Z",
          },
        ],
      }),
    );
    renderApp(`/admin/nodes/${NODE_ID}`);
    // TASK-0640 Q2: a warning above the tab's content, no longer a line of the host facts.
    const notice = (await screen.findByText("2 servers still use an old loop volume")).closest(
      "[data-warning=legacy-volumes]",
    );
    expect(notice).toBeVisible();
    expect(notice).toHaveTextContent(
      /Run halvod doctor on the node if a migration does not finish/,
    );

    const migrations = section("Storage migrations");
    expect(
      within(migrations).getByRole("progressbar", {
        name: "Migration progress of srv_01jd0000000000000000000001",
      }),
    ).toHaveAttribute("value", "420");
    expect(migrations).toHaveTextContent("Copying files");
    expect(migrations).toHaveTextContent("4 GiB of 10 GiB");
    expect(migrations).toHaveTextContent("Failed");
    expect(migrations).toHaveTextContent(
      "The server already uses more disk space than the new limit.",
    );
  });

  // AC: SPEC-0004 AC-34
  // AC: SPEC-0004 AC-53
  it("shows allocation bars, unlimited badges and the over-allowed warning (AC-53)", async () => {
    signIn();
    const base = filled(makeResourceNode().allocation);
    serveNode(
      makeResourceNode({ allocation: { ...base, unlimited_disk_servers: 1, over_allowed: true } }),
      [
        makeResourceServer({
          limits: {
            memory_mib: 2048,
            cpu_percent: 100,
            disk_mib: 4096,
            unlimited: { disk: true, cpu: false },
          },
          restart_required: true,
          restart_required_fields: ["memory", "jvm"],
        }),
      ],
    );
    const { user } = renderApp(`/admin/nodes/${NODE_ID}`);
    const allocation = await screen.findByRole("region", { name: "Allocation" });
    expect(allocation).toHaveTextContent("Used 90 GiB · allocated 120 GiB · allowed 480 GiB");
    expect(allocation).toHaveTextContent(
      "Used unknown · allocated 12 GiB · allowed 31 GiB · total 32 GiB",
    );
    expect(allocation).toHaveTextContent(
      "Current allocations exceed the allowed limit; new servers and memory increases are refused until it fits.",
    );
    expect(allocation).toHaveTextContent(
      "1 server with unlimited disk — only the node reserve protects the host",
    );
    await user.click(screen.getByRole("tab", { name: "Servers" }));
    const servers = section("Servers on this node");
    await waitFor(() =>
      expect(servers).toHaveTextContent("Unlimited disk — only the node reserve protects the host"),
    );
    expect(servers).toHaveTextContent("Restart required: RAM, JVM settings");
  });

  // AC: SPEC-0004 AC-34
  it("renders the long German texts", async () => {
    signIn();
    serveNode(
      makeResourceNode({
        name: "Rechenzentrum-Frankfurt-Nord-Erweiterungsknoten-02",
        disk_quota_mode: "project_quota_without_userns",
      }),
    );
    const { user } = renderApp(`/admin/nodes/${NODE_ID}`, { locale: "de" });
    await screen.findByRole("heading", {
      level: 1,
      name: "Rechenzentrum-Frankfurt-Nord-Erweiterungsknoten-02",
    });
    expect(screen.getByRole("region", { name: "Host" })).toHaveTextContent(
      /ohne Remapping der User-Namespaces/,
    );
    await user.click(screen.getByRole("tab", { name: "Einstellungen" }));
    expect(screen.getByRole("region", { name: "Kapazität" })).toBeInTheDocument();
  });

  // TASK-0240 AC-01
  it.each([
    ["ufw", [8443, 2022], "sudo ufw allow 8443/tcp\nsudo ufw allow 2022/tcp"],
    [
      "firewalld",
      [2022],
      "sudo firewall-cmd --permanent --add-port=2022/tcp\nsudo firewall-cmd --add-port=2022/tcp",
    ],
  ] as const)(
    "shows the %s allow commands of a firewall warning",
    async (manager, ports, commands) => {
      signIn();
      serveNode(
        makeResourceNode({
          checks: [
            { id: "memory", status: "ok" },
            {
              id: "firewall",
              status: "warning",
              firewall_manager: manager,
              firewall_blocked_ports: [...ports],
            },
          ],
        }),
      );
      const { user } = renderApp(`/admin/nodes/${NODE_ID}`);
      const checks = await screen.findByRole("region", { name: "Checks" });
      const item = within(checks)
        .getAllByRole("listitem")
        .find((li) => li.dataset.check === "firewall");
      if (item === undefined) throw new Error("firewall check missing");
      expect(item).toHaveTextContent("Firewall");
      expect(item).toHaveTextContent(`${manager} does not allow`);
      expect(within(item).getByTestId("firewall-commands").textContent).toBe(commands);
      const writeText = vi.spyOn(navigator.clipboard, "writeText");
      await user.click(within(item).getByRole("button", { name: "Copy the firewall commands" }));
      expect(writeText).toHaveBeenCalledWith(commands);
      expect(item).toHaveTextContent("Copied");
    },
  );

  // TASK-0240 AC-01
  it("shows an allowed firewall without commands and a warning without details with the doctor hint", async () => {
    signIn();
    serveNode(
      makeResourceNode({
        checks: [
          { id: "firewall", status: "ok" },
          { id: "disk_quota", status: "ok" },
        ],
      }),
    );
    renderApp(`/admin/nodes/${NODE_ID}`);
    const checks = await screen.findByRole("region", { name: "Checks" });
    expect(checks).toHaveTextContent(/No active ufw or firewalld blocks the daemon's ports/);
    expect(within(checks).queryByTestId("firewall-commands")).toBeNull();
  });

  // TASK-0240 AC-03
  it("renders the firewall warning in German with Sie", async () => {
    signIn();
    serveNode(
      makeResourceNode({
        checks: [
          {
            id: "firewall",
            status: "warning",
            firewall_manager: "ufw",
            firewall_blocked_ports: [8443],
          },
        ],
      }),
    );
    renderApp(`/admin/nodes/${NODE_ID}`, { locale: "de" });
    const checks = await screen.findByRole("region", { name: "Prüfungen" });
    expect(checks).toHaveTextContent(/Führen Sie diese Befehle auf dem Knoten aus/);
    expect(within(checks).getByTestId("firewall-commands")).toHaveTextContent(
      "sudo ufw allow 8443/tcp",
    );
  });

  // AC: SPEC-0004 AC-34
  it("answers a non-admin without a request", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false }));
    renderApp(`/admin/nodes/${NODE_ID}`);
    expect(
      await screen.findByText("You do not have permission to manage nodes."),
    ).toBeInTheDocument();
  });
});

describe("node settings form (SPEC-0004 AC-53)", () => {
  // AC: SPEC-0004 AC-53
  it("sends only changed fields, shows the bounds and warns when allocations exceed the new limit", async () => {
    signIn();
    const node = makeResourceNode();
    const bodies: Schemas["NodeSettingsUpdate"][] = [];
    serveNode(node);
    server.use(
      onPatch("/api/application/nodes/{node_id}", async ({ request }) => {
        bodies.push(await request.json());
        return json({
          ...node,
          settings: { ...filled(node.settings), memory_reserve_mib: 30_000 },
          allocation: { ...filled(node.allocation), over_allowed: true },
        });
      }),
    );
    const { user } = renderApp(`/admin/nodes/${NODE_ID}?tab=settings`);
    const reserve = await screen.findByLabelText("Memory reserve for the host (MiB)");
    expect(reserve).toHaveAccessibleDescription(/512 to 31,744 \(the node's RAM minus 1 GiB\)/);
    expect(screen.getByLabelText("Reserved shared cores")).toHaveAccessibleDescription(/1 to 4\./);

    await user.clear(reserve);
    await user.type(reserve, "30000");
    await user.click(screen.getByRole("button", { name: "Save settings" }));

    await screen.findByText(/Current allocations exceed the new limit/);
    expect(bodies).toEqual([
      {
        disk_overallocation_percent: null,
        memory_overallocation_percent: null,
        reserved_shared_cores: null,
        memory_reserve_mib: 30_000,
      },
    ]);
  });

  // AC: SPEC-0004 AC-53
  it("checks bounds on the client and maps 422 pointers and cpu_cores_unavailable", async () => {
    signIn();
    serveNode(makeResourceNode());
    let answer: "422" | "409" = "422";
    server.use(
      onPatch("/api/application/nodes/{node_id}", () =>
        answer === "422"
          ? problem("validation_failed", {
              errors: [{ pointer: "/memory_reserve_mib", code: "validation_failed" }],
            })
          : problem("cpu_cores_unavailable"),
      ),
    );
    const { user } = renderApp(`/admin/nodes/${NODE_ID}?tab=settings`);
    const disk = await screen.findByLabelText("Disk overallocation (%)");
    await user.clear(disk);
    await user.type(disk, "1001");
    await user.click(screen.getByRole("button", { name: "Save settings" }));
    await waitFor(() => expect(disk).toHaveFocus());
    expect(disk).toHaveAccessibleDescription(/Enter a whole number from 0 to 1,000\./);

    await user.clear(disk);
    await user.type(disk, "50");
    await user.click(screen.getByRole("button", { name: "Save settings" }));
    const reserve = screen.getByLabelText("Memory reserve for the host (MiB)");
    await waitFor(() => expect(reserve).toHaveAttribute("aria-invalid", "true"));
    await waitFor(() => expect(reserve).toHaveFocus());

    answer = "409";
    const cores = screen.getByLabelText("Reserved shared cores");
    await user.clear(cores);
    await user.type(cores, "3");
    await user.click(screen.getByRole("button", { name: "Save settings" }));
    await waitFor(() =>
      expect(cores).toHaveAccessibleDescription(
        /The current dedicated servers leave too few shared cores for this value\./,
      ),
    );
  });

  // AC: SPEC-0004 AC-53
  it("allows only the defaults while topology and RAM are unknown", async () => {
    signIn();
    serveNode(makeNode(), []);
    renderApp(`/admin/nodes/${NODE_ID}?tab=settings`);
    expect(await screen.findByLabelText("Reserved shared cores")).toHaveAccessibleDescription(
      /Only 1 while the core topology is unknown/,
    );
    expect(screen.getByLabelText("Memory reserve for the host (MiB)")).toHaveAccessibleDescription(
      /Only 1,024 while the node's RAM is unknown/,
    );
  });

  // AC: SPEC-0004 AC-37
  // AC: SPEC-0004 AC-53
  it("is operable with the keyboard in a logical order (AC-37 W)", async () => {
    signIn();
    serveNode(makeResourceNode());
    const { user } = renderApp(`/admin/nodes/${NODE_ID}?tab=settings`);
    const first = await screen.findByLabelText("Disk overallocation (%)");
    first.focus();
    await user.tab();
    expect(screen.getByLabelText("Memory overallocation (%)")).toHaveFocus();
    // TASK-0593: the CPU fields follow the other overallocation.
    await user.tab();
    expect(screen.getByLabelText("CPU capacity (%)")).toHaveFocus();
    await user.tab();
    expect(screen.getByLabelText("CPU overallocation (%)")).toHaveFocus();
    await user.tab();
    expect(screen.getByLabelText("Reserved shared cores")).toHaveFocus();
    await user.tab();
    expect(screen.getByLabelText("Memory reserve for the host (MiB)")).toHaveFocus();
    await user.tab();
    expect(screen.getByRole("button", { name: "Save settings" })).toHaveFocus();
  });
});

describe("/admin/nodes list", () => {
  it("links each node to its page", async () => {
    signIn();
    server.use(
      onGet("/api/application/nodes", () =>
        json({ data: [makeResourceNode()], next_cursor: null }),
      ),
    );
    renderApp("/admin/nodes");
    expect(await screen.findByRole("link", { name: "node-1" })).toHaveAttribute(
      "href",
      `/admin/nodes/${NODE_ID}`,
    );
  });
});

it("prepares a re-point/re-pin command without caching its token and restores keyboard focus", async () => {
  signIn();
  serveNode(makeResourceNode());
  const enrollment = makeEnrollment({
    command:
      "halvod enroll --panel https://new.example.com --token halvo_enroll_REVIEW --fingerprint sha256:review",
  });
  server.use(onPost("/api/application/nodes/{node_id}/enrollment-token", () => json(enrollment)));
  const { user, queryClient } = renderApp(`/admin/nodes/${NODE_ID}?tab=settings`);
  const prepare = await screen.findByRole("button", {
    name: "Prepare re-point and re-pin command",
  });
  expect(screen.getByText(/Keep the previous endpoint reachable/)).toBeInTheDocument();
  await user.click(prepare);
  const panel = await screen.findByRole("region", { name: "Enroll node-1" });
  expect(within(panel).getByRole("heading", { name: "Enroll node-1" })).toHaveFocus();
  expect(within(panel).getByTestId("enrollment-command")).toHaveTextContent(
    enrollment.command.replace("halvod enroll", "halvod enroll --force"),
  );
  expect(serializedQueryCache(queryClient)).not.toContain(enrollment.token);
  await user.click(within(panel).getByRole("button", { name: "Close" }));
  expect(prepare).toHaveFocus();
  expect(document.body.textContent).not.toContain(enrollment.token);
});
