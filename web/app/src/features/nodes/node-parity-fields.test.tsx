// TASK-0593 AC-01 (node fields) and AC-02 (bulk power): description, public
// flag, SFTP alias, CPU capacity and overallocation, the upload limit, the
// SFTP limits and key-only mode edit and validate; bulk power shows the
// result of every server.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { type PowerRun, powerOutcome } from "@/features/nodes/node-bulk-power";
import {
  checkDescription,
  checkSftpAlias,
  sftpHost,
  sftpNumber,
  unappliedReason,
} from "@/features/nodes/node-field-model";
import type { Node, Schemas, Server } from "@/lib/api";
import { makeResourceNode, makeResourceServer, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const NODE_ID = "node_01jd0000000000000000000001";
const SETTINGS = `/admin/nodes/${NODE_ID}?tab=settings`;
const SERVERS = `/admin/nodes/${NODE_ID}?tab=servers`;
const NULLS = {
  disk_overallocation_percent: null,
  memory_overallocation_percent: null,
  reserved_shared_cores: null,
  memory_reserve_mib: null,
};

function serveNode(node: Node, servers: Server[] = [makeResourceServer()]) {
  serveAdminServers(servers);
  network.use(onGet("/api/application/nodes/{node_id}", () => json(node)));
}

/** Records every PATCH body and answers with the node merged with it. */
function recordPatches(node: Node) {
  const bodies: Schemas["NodeSettingsUpdate"][] = [];
  network.use(
    onPatch("/api/application/nodes/{node_id}", async ({ request }) => {
      const body = await request.json();
      bodies.push(body);
      const { description, public: isPublic, sftp_alias: alias } = body;
      return json({
        ...node,
        ...(description !== undefined ? { description } : {}),
        ...(isPublic !== undefined ? { public: isPublic } : {}),
        ...(alias !== undefined ? { sftp_alias: alias } : {}),
        ...(body.cpu_capacity_percent !== undefined
          ? { cpu_capacity_percent: body.cpu_capacity_percent }
          : {}),
        settings: {
          ...(node.settings ?? {
            disk_overallocation_percent: 0,
            memory_overallocation_percent: 0,
            reserved_shared_cores: 1,
            memory_reserve_mib: 1024,
          }),
          ...(body.upload_limit_mib !== undefined && body.upload_limit_mib !== null
            ? { upload_limit_mib: body.upload_limit_mib }
            : {}),
          ...(body.sftp_key_only !== undefined && body.sftp_key_only !== null
            ? { sftp_key_only: body.sftp_key_only }
            : {}),
        },
      });
    }),
  );
  return bodies;
}

describe("node field rules (TASK-0593 AC-01)", () => {
  it("checks descriptions and SFTP aliases and derives the SFTP host", () => {
    expect(checkDescription("Frankfurt, Ryzen 9")).toBe(true);
    expect(checkDescription("x".repeat(500))).toBe(true);
    expect(checkDescription("x".repeat(501))).toBe(false);
    expect(checkDescription("line\nbreak")).toBe(false);
    expect(checkDescription("bell\u0007")).toBe(false);
    expect(checkDescription("c1\u0085")).toBe(false);

    expect(checkSftpAlias("sftp.example.com")).toBe(true);
    expect(checkSftpAlias("203.0.113.9")).toBe(true);
    expect(checkSftpAlias("2001:db8::9")).toBe(true);
    expect(checkSftpAlias("node-1.")).toBe(true);
    expect(checkSftpAlias("")).toBe(false);
    expect(checkSftpAlias("bad host")).toBe(false);
    expect(checkSftpAlias("-dash.example")).toBe(false);
    expect(checkSftpAlias("300.1.1.1")).toBe(false);
    expect(checkSftpAlias(`${"a".repeat(64)}.example`)).toBe(false);
    expect(checkSftpAlias("a".repeat(254))).toBe(false);

    expect(sftpHost({ public_url: "https://node-1.example.com:8443", sftp_alias: null })).toBe(
      "node-1.example.com",
    );
    expect(sftpHost({ public_url: "https://[2001:db8::1]:8443", sftp_alias: null })).toBe(
      "2001:db8::1",
    );
    expect(
      sftpHost({ public_url: "https://node-1.example.com", sftp_alias: "files.example" }),
    ).toBe("files.example");
  });

  it("falls back to the contract defaults and reads unapplied reasons", () => {
    expect(sftpNumber(undefined, "sftp_max_sessions_per_user_server")).toBe(4);
    expect(sftpNumber(undefined, "sftp_max_authenticating_connections_per_ip")).toBe(8);
    expect(sftpNumber(undefined, "upload_limit_mib")).toBe(0);
    const settings: Schemas["NodeSettings"] = {
      disk_overallocation_percent: 0,
      memory_overallocation_percent: 0,
      reserved_shared_cores: 1,
      memory_reserve_mib: 1024,
      upload_limit_mib: 512,
      unapplied_fields: [{ field: "upload_limit_mib", reason: "node_outdated" }],
    };
    expect(sftpNumber(settings, "upload_limit_mib")).toBe(512);
    expect(unappliedReason(settings, "upload_limit_mib")).toBe("node_outdated");
    expect(unappliedReason(settings, "sftp_key_only")).toBeUndefined();
  });
});

describe("general node details (TASK-0593 AC-01)", () => {
  it("edits description, public flag and SFTP alias and sends only the changed fields", async () => {
    signIn();
    const node = makeResourceNode({ sftp_port: 2022 });
    serveNode(node);
    const bodies = recordPatches(node);
    const { user } = renderApp(SETTINGS);

    const description = await screen.findByLabelText("Description");
    await user.type(description, "Frankfurt, Ryzen 9");
    const isPublic = screen.getByRole("switch", { name: /Public: automatic placement/ });
    expect(isPublic).toBeChecked();
    await user.click(isPublic);
    const alias = screen.getByLabelText("SFTP alias");
    expect(alias).toHaveAccessibleDescription(/SFTP address: node-1\.example\.com:2022/);
    await user.type(alias, "files.example.com");
    expect(alias).toHaveAccessibleDescription(/SFTP address: files\.example\.com:2022/);
    await user.click(screen.getByRole("button", { name: "Save details" }));

    await screen.findByText("The details were saved.");
    expect(bodies).toEqual([
      {
        ...NULLS,
        description: "Frankfurt, Ryzen 9",
        public: false,
        sftp_alias: "files.example.com",
      },
    ]);

    // Clearing both texts sends null, which clears them; an unchanged form sends nothing.
    await user.clear(description);
    await user.clear(alias);
    await user.click(screen.getByRole("button", { name: "Save details" }));
    await waitFor(() => expect(bodies).toHaveLength(2));
    expect(bodies[1]).toEqual({ ...NULLS, description: null, sftp_alias: null });
    await user.click(screen.getByRole("button", { name: "Save details" }));
    await screen.findByText("Nothing to save: nothing was changed.");
    expect(bodies).toHaveLength(2);
  });

  it("refuses an invalid alias and description on the client and maps 422 pointers", async () => {
    signIn();
    const node = makeResourceNode();
    serveNode(node);
    let calls = 0;
    network.use(
      onPatch("/api/application/nodes/{node_id}", () => {
        calls += 1;
        return problem("validation_failed", {
          errors: [{ pointer: "/sftp_alias", code: "validation_failed" }],
        });
      }),
    );
    const { user } = renderApp(SETTINGS);
    const alias = await screen.findByLabelText("SFTP alias");
    await user.type(alias, "bad host!");
    const description = screen.getByLabelText("Description");
    fireEvent.change(description, { target: { value: "bell\u0007" } });
    await user.click(screen.getByRole("button", { name: "Save details" }));
    await waitFor(() => expect(description).toHaveFocus());
    expect(description).toHaveAccessibleDescription(/without control characters/);
    expect(alias).toHaveAttribute("aria-invalid", "true");
    expect(alias).toHaveAccessibleDescription(/Enter a host name or an IP address/);
    expect(calls).toBe(0);

    // A value the client accepts but the panel refuses lands on its field.
    fireEvent.change(description, { target: { value: "" } });
    await user.clear(alias);
    await user.type(alias, "sftp.example.com");
    await user.click(screen.getByRole("button", { name: "Save details" }));
    await waitFor(() => expect(alias).toHaveFocus());
    expect(alias).toHaveAttribute("aria-invalid", "true");
    expect(calls).toBe(1);
  });

  it("marks a node that is not public in the header and shows its description", async () => {
    signIn();
    serveNode(makeResourceNode({ public: false, description: "Reserve für Turniere" }));
    renderApp(`/admin/nodes/${NODE_ID}`);
    expect(await screen.findByText("Not public")).toBeInTheDocument();
    expect(screen.getByText("Reserve für Turniere")).toBeInTheDocument();
  });
});

describe("CPU capacity and overallocation (TASK-0593 AC-01)", () => {
  it("sends a changed CPU capacity and refuses values out of bounds", async () => {
    signIn();
    const node = makeResourceNode({ cpu_capacity_percent: 0, cpu_overallocation_percent: 0 });
    serveNode(node);
    const bodies = recordPatches(node);
    const { user } = renderApp(SETTINGS);
    const capacity = await screen.findByLabelText("CPU capacity (%)");
    expect(capacity).toHaveAccessibleDescription(/0 to 25,600\. 100 equals one logical core/);
    const over = screen.getByLabelText("CPU overallocation (%)");
    await user.clear(over);
    await user.type(over, "1001");
    await user.click(screen.getByRole("button", { name: "Save settings" }));
    await waitFor(() => expect(over).toHaveFocus());
    expect(over).toHaveAccessibleDescription(/Enter a whole number from 0 to 1,000\./);
    expect(bodies).toHaveLength(0);

    await user.clear(over);
    await user.type(over, "0");
    await user.clear(capacity);
    await user.type(capacity, "1600");
    await user.click(screen.getByRole("button", { name: "Save settings" }));
    await screen.findByText("The settings were saved.");
    expect(bodies).toEqual([{ ...NULLS, cpu_capacity_percent: 1600 }]);
  });
});

describe("fields a node locks without --no-remote-settings (TASK-0682 AC-01)", () => {
  // Task: TASK-0682 AC-01
  it("keeps a capacity and a backup field read-only", async () => {
    signIn();
    serveNode(
      makeResourceNode({
        remote_settings_disabled: false,
        remote_settings_locked_fields: ["memory_reserve_mib", "backup_upload_limit_kib"],
      }),
    );
    renderApp(SETTINGS);
    for (const name of ["Memory reserve for the host (MiB)", "Upload limit (KiB/s)"]) {
      const field = await screen.findByLabelText(name);
      expect(field).toHaveAttribute("readonly");
      expect(field).toHaveAccessibleDescription(/Locked by the node's configuration\./);
    }
    expect(screen.getByLabelText("Reserved shared cores")).not.toHaveAttribute("readonly");
    expect(screen.getByLabelText("Download limit (KiB/s)")).not.toHaveAttribute("readonly");
    expect(
      screen.queryByText("Remote settings are turned off on this node"),
    ).not.toBeInTheDocument();
  });
});

describe("SFTP and upload settings (TASK-0593 AC-01)", () => {
  it("edits the upload limit, the SFTP limits and key-only mode", async () => {
    signIn();
    const node = makeResourceNode();
    serveNode(node);
    const bodies = recordPatches(node);
    const { user } = renderApp(SETTINGS);
    const upload = await screen.findByLabelText("Upload limit per file (MiB)");
    expect(upload).toHaveValue(0);
    const sessions = screen.getByLabelText("SFTP sessions per user and server");
    expect(sessions).toHaveValue(4);
    expect(screen.getByLabelText("SFTP logins in progress per IP address")).toHaveValue(8);
    await user.clear(sessions);
    await user.type(sessions, "0");
    await user.click(screen.getByRole("button", { name: "Save SFTP and uploads" }));
    await waitFor(() => expect(sessions).toHaveFocus());
    expect(sessions).toHaveAccessibleDescription(/Enter a whole number from 1 to 128\./);
    expect(bodies).toHaveLength(0);

    await user.clear(sessions);
    await user.type(sessions, "4");
    await user.clear(upload);
    await user.type(upload, "2048");
    await user.click(screen.getByRole("switch", { name: "SFTP with SSH keys only" }));
    await user.click(screen.getByRole("button", { name: "Save SFTP and uploads" }));
    await screen.findByText("The SFTP and upload settings were saved.");
    expect(bodies).toEqual([{ ...NULLS, upload_limit_mib: 2048, sftp_key_only: true }]);
  });

  it("explains a refusal for an older node and names unapplied overrides", async () => {
    signIn();
    const node = makeResourceNode();
    serveNode({
      ...node,
      settings: {
        disk_overallocation_percent: 0,
        memory_overallocation_percent: 0,
        reserved_shared_cores: 1,
        memory_reserve_mib: 1024,
        sftp_key_only: true,
        unapplied_fields: [{ field: "sftp_key_only", reason: "feature_unavailable" }],
      },
    });
    network.use(onPatch("/api/application/nodes/{node_id}", () => problem("feature_unavailable")));
    const { user } = renderApp(SETTINGS);
    const keyOnly = await screen.findByRole("switch", { name: "SFTP with SSH keys only" });
    expect(keyOnly).toBeChecked();
    expect(keyOnly).toHaveAccessibleDescription(/does not support this setting/);
    const upload = screen.getByLabelText("Upload limit per file (MiB)");
    await user.clear(upload);
    await user.type(upload, "100");
    await user.click(screen.getByRole("button", { name: "Save SFTP and uploads" }));
    expect(
      await screen.findByText(
        /cannot apply these settings yet\. Update the node and try again; nothing was saved\./,
      ),
    ).toBeInTheDocument();
  });

  // Task: TASK-0682 AC-01
  it("keeps the upload limit read-only when the node locks it", async () => {
    signIn();
    const node = makeResourceNode({
      remote_settings_disabled: false,
      remote_settings_locked_fields: ["upload_limit_mib"],
    });
    serveNode(node);
    const bodies = recordPatches(node);
    const { user } = renderApp(SETTINGS);
    const upload = await screen.findByLabelText("Upload limit per file (MiB)");
    expect(upload).toHaveAttribute("readonly");
    expect(upload).toHaveAccessibleDescription(/Locked by the node's configuration\./);
    for (const name of [
      "SFTP sessions per user and server",
      "SFTP logins in progress per IP address",
    ]) {
      expect(screen.getByLabelText(name)).not.toHaveAttribute("readonly");
      expect(screen.getByLabelText(name)).not.toHaveAccessibleDescription(/Locked by the node/);
    }
    await user.click(screen.getByRole("switch", { name: "SFTP with SSH keys only" }));
    await user.click(screen.getByRole("button", { name: "Save SFTP and uploads" }));
    await screen.findByText("The SFTP and upload settings were saved.");
    expect(bodies).toEqual([{ ...NULLS, sftp_key_only: true }]);
  });

  // Task: TASK-0682 AC-01
  it("drops what was typed into the upload limit when the node locks it meanwhile", async () => {
    signIn();
    const node = makeResourceNode();
    serveNode(node);
    const bodies = recordPatches(node);
    const { user, queryClient } = renderApp(SETTINGS);
    const upload = await screen.findByLabelText("Upload limit per file (MiB)");
    await user.clear(upload);
    await user.type(upload, "2048");
    await user.click(screen.getByRole("switch", { name: "SFTP with SSH keys only" }));
    serveNode({ ...node, remote_settings_locked_fields: ["upload_limit_mib"] });
    await act(() => queryClient.invalidateQueries());
    await waitFor(() => expect(upload).toHaveAttribute("readonly"));
    expect(upload).toHaveValue(0);
    await user.click(screen.getByRole("button", { name: "Save SFTP and uploads" }));
    await screen.findByText("The SFTP and upload settings were saved.");
    expect(bodies).toEqual([{ ...NULLS, sftp_key_only: true }]);
  });

  it("is operable with the keyboard in a logical order", async () => {
    signIn();
    serveNode(makeResourceNode());
    const { user } = renderApp(SETTINGS);
    const first = await screen.findByLabelText("Upload limit per file (MiB)");
    first.focus();
    await user.tab();
    expect(screen.getByLabelText("SFTP sessions per user and server")).toHaveFocus();
    await user.tab();
    expect(screen.getByLabelText("SFTP logins in progress per IP address")).toHaveFocus();
    await user.tab();
    expect(screen.getByRole("switch", { name: "SFTP with SSH keys only" })).toHaveFocus();
    await user.tab();
    expect(screen.getByRole("button", { name: "Save SFTP and uploads" })).toHaveFocus();
  });
});

describe("bulk power (TASK-0593 AC-02)", () => {
  const run: PowerRun = {
    action: "restart",
    queued: 2,
    startedAt: Date.parse("2026-12-21T10:00:00Z"),
    before: new Map([["srv_01jd0000000000000000000001", "cmd_01jd0000000000000000000001"]]),
  };
  const command = (overrides: Partial<NonNullable<Server["last_command"]>>) => ({
    id: "cmd_01jd0000000000000000000009",
    action: "restart" as const,
    status: "succeeded" as const,
    error_type: null,
    created_at: "2026-12-21T10:00:01Z",
    completed_at: null,
    ...overrides,
  });

  it("derives each server's result from its last command", () => {
    const lobby = makeResourceServer();
    expect(powerOutcome(run, undefined, false)).toEqual({ kind: "loading" });
    expect(powerOutcome(run, undefined, true)).toEqual({ kind: "unknown" });
    // The same command as before the run: no target.
    expect(
      powerOutcome(
        run,
        { ...lobby, last_command: command({ id: "cmd_01jd0000000000000000000001" }) },
        false,
      ),
    ).toEqual({ kind: "untouched" });
    expect(powerOutcome(run, { ...lobby, last_command: command({}) }, false)).toEqual({
      kind: "succeeded",
    });
    expect(
      powerOutcome(run, { ...lobby, last_command: command({ status: "accepted" }) }, false),
    ).toEqual({ kind: "running" });
    expect(
      powerOutcome(
        run,
        {
          ...lobby,
          last_command: command({
            status: "failed",
            error_type: "urn:halvo:problem:start_timeout",
          }),
        },
        false,
      ),
    ).toEqual({ kind: "failed", code: "start_timeout" });
    // Not cached before: an old command is no target, a new one is.
    const other = { ...lobby, id: "srv_01jd0000000000000000000002" };
    expect(
      powerOutcome(
        run,
        { ...other, last_command: command({ created_at: "2026-12-21T09:00:00Z" }) },
        false,
      ),
    ).toEqual({ kind: "untouched" });
    expect(
      powerOutcome(run, { ...other, last_command: command({ action: "stop" }) }, false),
    ).toEqual({
      kind: "untouched",
    });
  });

  it("confirms, sends the action and lists the result of every server", async () => {
    signIn();
    const lobby = makeResourceServer({ last_command: null });
    const survival = makeResourceServer({
      id: "srv_01jd0000000000000000000002",
      name: "Survival",
      last_command: null,
    });
    const creative = makeResourceServer({
      id: "srv_01jd0000000000000000000003",
      name: "Creative",
      runtime_state: "offline",
      last_command: null,
    });
    let sent = false;
    const after = (server: Server): Server => {
      if (!sent) return server;
      if (server.id === lobby.id) {
        return {
          ...server,
          last_command: command({
            id: "cmd_01jd0000000000000000000011",
            created_at: new Date().toISOString(),
          }),
        };
      }
      if (server.id === survival.id) {
        return {
          ...server,
          runtime_state: "offline",
          last_command: command({
            id: "cmd_01jd0000000000000000000012",
            status: "failed",
            error_type: "urn:halvo:problem:start_timeout",
            created_at: new Date().toISOString(),
          }),
        };
      }
      return server;
    };
    serveNode(makeResourceNode(), [lobby, survival, creative]);
    const bodies: unknown[] = [];
    network.use(
      onGet("/api/client/servers/{server_id}", ({ params }) => {
        const found = [lobby, survival, creative].find((s) => s.id === params.server_id);
        return found === undefined ? problem("not_found") : json(after(found));
      }),
      onPost("/api/application/nodes/{node_id}/power", async ({ request }) => {
        bodies.push(await request.json());
        sent = true;
        return json({ queued: 2 }, 202);
      }),
    );
    const { user } = renderApp(SERVERS);
    const section = await screen.findByRole("region", { name: "Power for all servers" });
    await user.selectOptions(await within(section).findByLabelText("Action"), "Restart");
    await user.click(within(section).getByRole("button", { name: "Send to all servers" }));
    const dialog = await screen.findByRole("alertdialog", {
      name: "Restart the servers on node-1?",
    });
    expect(dialog).toHaveTextContent("The node has 3 servers.");
    await user.click(within(dialog).getByRole("button", { name: "Restart" }));

    expect(
      await within(section).findByText("The command was queued for 2 servers."),
    ).toBeInTheDocument();
    expect(bodies).toEqual([{ action: "restart" }]);
    const results = within(section).getByRole("region", { name: "Results: Restart" });
    await waitFor(() =>
      expect(within(results).getByText("1 done, 1 failed, 0 in progress.")).toBeInTheDocument(),
    );
    const rows = within(results).getAllByRole("listitem");
    expect(rows.map((row) => row.getAttribute("data-power-result"))).toEqual([
      "succeeded",
      "failed",
      "untouched",
    ]);
    expect(within(rows[0] as HTMLElement).getByRole("link", { name: "Lobby" })).toHaveAttribute(
      "href",
      `/admin/servers/${lobby.id}`,
    );
    expect(rows[1]).toHaveTextContent(/Failed:/);
    expect(rows[2]).toHaveTextContent("Not affected");
    expect(
      within(results).getByText(/Some servers did not complete the action/),
    ).toBeInTheDocument();
  });

  it("keeps the dialog open with the reason when the panel refuses the whole action", async () => {
    signIn();
    serveNode(makeResourceNode(), [makeResourceServer()]);
    network.use(
      onPost("/api/application/nodes/{node_id}/power", () => problem("server_suspended")),
    );
    const { user } = renderApp(SERVERS);
    const section = await screen.findByRole("region", { name: "Power for all servers" });
    await user.selectOptions(await within(section).findByLabelText("Action"), "Stop");
    await user.click(within(section).getByRole("button", { name: "Send to all servers" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Stop the servers on node-1?" });
    await user.click(within(dialog).getByRole("button", { name: "Stop" }));
    expect(await within(dialog).findByText(/No server was changed\./)).toBeInTheDocument();
    expect(within(section).queryByRole("region", { name: /Results/ })).toBeNull();
  });

  it("says when the node has no servers", async () => {
    signIn();
    serveNode(makeResourceNode(), []);
    renderApp(SERVERS);
    const section = await screen.findByRole("region", { name: "Power for all servers" });
    expect(
      await within(section).findByText("There are no servers on this node."),
    ).toBeInTheDocument();
    expect(within(section).queryByRole("button", { name: "Send to all servers" })).toBeNull();
  });

  it("is hidden without admin.nodes.power", async () => {
    const all = { all: true, node_ids: [] };
    signIn(makeUser({ root_admin: false }), [
      { permission: "admin.nodes.manage", scope: all },
      { permission: "admin.nodes.read", scope: all },
      { permission: "admin.servers.read", scope: all },
    ]);
    serveNode(makeResourceNode(), [makeResourceServer()]);
    renderApp(SERVERS);
    expect(await screen.findByRole("region", { name: "Servers on this node" })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Power for all servers" })).toBeNull();
  });
});
