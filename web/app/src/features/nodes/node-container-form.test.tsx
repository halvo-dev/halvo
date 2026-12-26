// TASK-0592 AC-01: the container defaults of a node. The bounds, the DNS rules,
// both forms with their own request, and the answers of an older daemon.
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { parseDnsServers } from "@/features/nodes/node-container-model";
import type { Node, NodeSettings, Schemas } from "@/lib/api";
import * as permissions from "@/lib/permissions";
import { makeResourceNode, makeResourceServer } from "@/mocks/fixtures";
import { json, onGet, onPatch, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const PAGE = "/admin/nodes/node_01jd0000000000000000000001?tab=settings";
const SETTINGS: NodeSettings = {
  disk_overallocation_percent: 0,
  memory_overallocation_percent: 0,
  reserved_shared_cores: 1,
  memory_reserve_mib: 1024,
};
const NULLS = {
  disk_overallocation_percent: null,
  memory_overallocation_percent: null,
  reserved_shared_cores: null,
  memory_reserve_mib: null,
};

function serve(
  settings: Partial<NodeSettings> = {},
  answer?: () => ReturnType<typeof problem>,
): Schemas["NodeSettingsUpdate"][] {
  const node: Node = makeResourceNode({ settings: { ...SETTINGS, ...settings } });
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

const section = async () =>
  within(await screen.findByRole("region", { name: "Container defaults" }));

afterEach(() => {
  vi.restoreAllMocks();
});

describe("DNS servers (TASK-0592 AC-01)", () => {
  // Task: TASK-0592 AC-01
  it("reads up to three addresses in canonical form", () => {
    expect(parseDnsServers("")).toEqual({ servers: [] });
    expect(parseDnsServers(" 9.9.9.9\n\n10.0.0.53, 2620:FE:0:0::FE ")).toEqual({
      servers: ["9.9.9.9", "10.0.0.53", "2620:fe::fe"],
    });
    expect(parseDnsServers("1.1.1.1 1.0.0.1 8.8.8.8 8.8.4.4").problem?.kind).toBe("too_many");
    expect(parseDnsServers("2001:db8::1\n2001:DB8:0::1").problem?.kind).toBe("duplicate");
    for (const value of ["dns.example.com", "1.1.1", "1.1.1.1/32", "fe80::1%eth0", "[::1]"]) {
      expect(parseDnsServers(value).problem).toEqual({ kind: "invalid", value });
    }
  });

  // Task: TASK-0592 AC-01
  it.each([
    "127.0.0.53",
    "0.0.0.0",
    "0.1.2.3",
    "169.254.169.254",
    "224.0.0.1",
    "255.255.255.255",
    "::",
    "::1",
    "::ffff:127.0.0.1",
    "::7f00:1",
    "fe80::1",
    "ff02::fb",
  ])("refuses %s", (value) => {
    expect(parseDnsServers(value).problem).toEqual({ kind: "refused", value });
  });
});

describe("container defaults of a node (TASK-0592 AC-01)", () => {
  // Task: TASK-0592 AC-01
  it("shows the defaults and saves only what changed", async () => {
    signIn();
    const bodies = serve();
    const { user } = renderApp(PAGE);
    const form = await section();
    const pids = form.getByLabelText("Process limit per server");
    expect(pids).toHaveValue(512);
    expect(pids).toHaveAccessibleDescription(/1 to 32,768, default 512\./);
    const size = form.getByLabelText("Size of /tmp (MiB)");
    expect(size).toHaveValue(100);
    expect(form.getByRole("switch", { name: "Run programs from /tmp" })).not.toBeChecked();

    await user.clear(pids);
    await user.type(pids, "1024");
    await user.click(form.getByRole("switch", { name: "Run programs from /tmp" }));
    await user.click(form.getByRole("switch", { name: "Repair file ownership at every start" }));
    await user.type(form.getByLabelText("DNS servers"), "9.9.9.9{Enter}2620:FE::FE");
    await user.click(form.getByRole("button", { name: "Save container defaults" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({
      ...NULLS,
      pids: 1024,
      tmpfs_exec: true,
      chown_on_start: true,
      dns_servers: ["9.9.9.9", "2620:fe::fe"],
    });
    expect(await form.findByText("The settings were saved.")).toBeInTheDocument();
    expect(form.getByLabelText("DNS servers")).toHaveValue("9.9.9.9\n2620:fe::fe");
  });

  // Task: TASK-0592 AC-01
  it("can clear the DNS servers and never offers the bridge MTU", async () => {
    signIn();
    const bodies = serve({ dns_servers: ["9.9.9.9"] });
    const { user } = renderApp(PAGE);
    const form = await section();
    await user.clear(form.getByLabelText("DNS servers"));
    await user.click(form.getByRole("button", { name: "Save container defaults" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({ ...NULLS, dns_servers: [] });
    expect(screen.queryByText(/MTU/i)).not.toBeInTheDocument();
  });

  // Task: TASK-0592 AC-01
  it("refuses bad values at their fields and sends nothing", async () => {
    signIn();
    const bodies = serve();
    const { user } = renderApp(PAGE);
    const form = await section();
    const size = form.getByLabelText("Size of /tmp (MiB)");
    await user.clear(size);
    await user.type(size, "4097");
    await user.type(form.getByLabelText("DNS servers"), "127.0.0.1");
    await user.click(form.getByRole("button", { name: "Save container defaults" }));
    await waitFor(() => expect(size).toHaveFocus());
    expect(size).toHaveAccessibleDescription(/Enter a whole number from 1 to 4,096\./);
    expect(form.getByLabelText("DNS servers")).toHaveAccessibleDescription(
      /127\.0\.0\.1 cannot be used/,
    );
    expect(bodies).toHaveLength(0);
  });

  // Task: TASK-0592 AC-01
  it("saves the console limits with a request of their own", async () => {
    signIn();
    const bodies = serve();
    const { user } = renderApp(PAGE);
    const form = await section();
    const lines = form.getByLabelText("Console lines per second");
    expect(lines).toHaveValue(2000);
    const kept = form.getByLabelText("Console lines kept");
    expect(kept).toHaveValue(500);
    await user.clear(kept);
    await user.type(kept, "5001");
    await user.click(form.getByRole("button", { name: "Save console limits" }));
    await waitFor(() => expect(kept).toHaveFocus());
    expect(kept).toHaveAccessibleDescription(/Enter a whole number from 1 to 5,000\./);
    await user.clear(kept);
    await user.type(kept, "1000");
    await user.clear(lines);
    await user.type(lines, "4000");
    await user.click(form.getByRole("button", { name: "Save console limits" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({
      ...NULLS,
      console_lines_per_second: 4000,
      console_backlog_lines: 1000,
    });
  });

  // Task: TASK-0592 AC-01
  it("explains the refusal of an older daemon and of a protected resolver", async () => {
    signIn();
    let answer = () => problem("feature_unavailable");
    serve({}, () => answer());
    const { user } = renderApp(PAGE);
    const form = await section();
    const dns = form.getByLabelText("DNS servers");
    await user.type(dns, "10.0.0.1");
    const save = form.getByRole("button", { name: "Save container defaults" });
    await user.click(save);
    expect(await form.findByRole("alert")).toHaveTextContent(
      /too old for these settings or does not support them.*nothing was saved/,
    );
    expect(dns).toHaveValue("10.0.0.1");

    answer = () =>
      problem("validation_failed", {
        errors: [{ pointer: "/dns_servers", code: "validation_failed" }],
      });
    await user.click(save);
    await waitFor(() => expect(dns).toHaveFocus());
    expect(dns).toHaveAccessibleDescription(/The panel refused a DNS server/);
  });

  // Task: TASK-0592 AC-01
  it("marks stored values the node does not apply", async () => {
    signIn();
    serve({
      pids: 900,
      unapplied_fields: [{ field: "pids", reason: "node_outdated" }],
    });
    renderApp(PAGE);
    const form = await section();
    expect(form.getByLabelText("Process limit per server")).toHaveAccessibleDescription(
      /Not applied: the node's daemon is too old/,
    );
    expect(form.getByLabelText("Size of /tmp (MiB)")).not.toHaveAccessibleDescription(
      /Not applied/,
    );
  });

  it("is read-only for a viewer", async () => {
    const real = permissions.canPerform;
    vi.spyOn(permissions, "canPerform").mockImplementation((user, permission, target) =>
      permission === "admin.nodes.manage" ? false : real(user, permission, target),
    );
    signIn();
    serve();
    renderApp(PAGE);
    const form = await section();
    expect(form.getByLabelText("Process limit per server")).toHaveAttribute("readonly");
    expect(form.getByLabelText("DNS servers")).toHaveAttribute("readonly");
    expect(form.getByRole("switch", { name: "Run programs from /tmp" })).toBeDisabled();
    expect(form.queryByRole("button", { name: /^Save/ })).not.toBeInTheDocument();
  });
});
