// TASK-0034 review round: cross-review M1, M2, m1–m8 and the
// web-design-guidelines findings (focus, aria-describedby, order, hit targets).
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { nodeKeys } from "@/features/nodes/node-queries";
import { serverKeys } from "@/features/servers/server-queries";
import type { AdminServer, Server } from "@/lib/api";
import * as permissions from "@/lib/permissions";
import {
  makeAdminServer,
  makeEggRecord,
  makeNode,
  makePaperDefinition,
  makeResourceNode,
  makeResourceServer,
  makeServer,
  makeVariable,
} from "@/mocks/fixtures";
import { json, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { clientServerFor } from "@/mocks/merged-server-page";
import { renderApp, signIn } from "@/test/app";
import { serveEggs } from "@/test/eggs";
import { server } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const SERVER_ID = "srv_01jd0000000000000000000001";
const NODE_ID = "node_01jd0000000000000000000001";

function admin(overrides: Partial<Server> = {}, jvm = true): AdminServer {
  return makeAdminServer({
    server: makeResourceServer(overrides),
    ...(jvm ? { jvm: { mode: "auto", profile: null, extra_flags: [] } } : {}),
  });
}

function serveAdmin(first: AdminServer, after?: AdminServer) {
  let calls = 0;
  server.use(
    onGet("/api/application/servers/{server_id}", () => {
      calls += 1;
      return json(calls === 1 || after === undefined ? first : after);
    }),
    // TASK-0435: the merged server page reads the server through the client API too.
    clientServerFor(() => (calls <= 1 || after === undefined ? first : after)),
    onGet("/api/application/nodes/{node_id}", () => json(makeResourceNode())),
  );
}

const pending: Server["pending_resource_update"] = {
  command_id: "cmd_01jd0000000000000000000009",
  state: "pending",
  error_type: null,
  requested_at: "2026-11-23T10:00:00Z",
  finished_at: null,
};

afterEach(() => {
  vi.restoreAllMocks();
});

describe("resource dialog after the review", () => {
  it("M1: invalidates every server query and the node after a sent change", async () => {
    signIn();
    serveAdmin(admin(), admin({ pending_resource_update: pending }));
    server.use(
      onPatch("/api/application/servers/{server_id}/resources", () =>
        json({ command_id: "cmd_01jd0000000000000000000009" }, 202),
      ),
    );
    const { user, queryClient } = renderApp(`/servers/${SERVER_ID}/startup`);
    await screen.findByRole("button", { name: "Edit resources" });
    // Views the admin may open next: the server page, the list and the node page.
    // TASK-0435: as the admin sees it (an owner's copy would fold the admin sections).
    queryClient.setQueryData(serverKeys.detail(SERVER_ID), {
      ...makeResourceServer(),
      access: "admin" as const,
    });
    queryClient.setQueryData(serverKeys.list(), { pages: [], pageParams: [] });
    queryClient.setQueryData([...nodeKeys.detail(NODE_ID), "resources"], makeResourceNode());
    const nodeBefore =
      queryClient.getQueryState([...nodeKeys.detail(NODE_ID), "resources"])?.dataUpdatedAt ?? 0;
    const serverBefore =
      queryClient.getQueryState(serverKeys.detail(SERVER_ID))?.dataUpdatedAt ?? 0;

    await user.click(screen.getByRole("button", { name: "Edit resources" }));
    const dialog = await screen.findByRole("dialog");
    const ram = within(dialog).getByLabelText("RAM (container, MiB)");
    await user.clear(ram);
    await user.type(ram, "4096");
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));

    // TASK-0435: the merged page observes the server query, so it is refetched at once too.
    await waitFor(() => {
      const state = queryClient.getQueryState(serverKeys.detail(SERVER_ID));
      expect(state?.isInvalidated === true || (state?.dataUpdatedAt ?? 0) > serverBefore).toBe(
        true,
      );
    });
    expect(queryClient.getQueryState(serverKeys.list())?.isInvalidated).toBe(true);
    // The node query has an observer in the dialog, so it is refetched at once.
    await waitFor(() => {
      const state = queryClient.getQueryState([...nodeKeys.detail(NODE_ID), "resources"]);
      expect(state?.isInvalidated === true || (state?.dataUpdatedAt ?? 0) > nodeBefore).toBe(true);
    });
  });

  it("a11y M1: moves focus to the open-change note when the trigger becomes disabled", async () => {
    signIn();
    serveAdmin(admin(), admin({ pending_resource_update: pending }));
    server.use(
      onPatch("/api/application/servers/{server_id}/resources", () =>
        json({ command_id: "cmd_01jd0000000000000000000009" }, 202),
      ),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    const trigger = await screen.findByRole("button", { name: "Edit resources" });
    expect(trigger).toHaveAttribute("aria-haspopup", "dialog");
    await user.click(trigger);
    const dialog = await screen.findByRole("dialog");
    const ram = within(dialog).getByLabelText("RAM (container, MiB)");
    await user.clear(ram);
    await user.type(ram, "4096");
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));

    const note = await screen.findByText(/A resource change is still open/);
    await waitFor(() => expect(note).toHaveFocus());
    expect(screen.getByRole("button", { name: "Edit resources" })).toBeDisabled();
  });

  it("M2: maps cpu_cores_unavailable by the mode the form shows now", async () => {
    signIn();
    serveAdmin(
      admin({
        limits: { memory_mib: 8192, cpu_percent: 100, disk_mib: 20_480 },
        cpu: { mode: "dedicated", dedicated_cores: 1, core_indexes: [1] },
      }),
    );
    server.use(
      onPatch("/api/application/servers/{server_id}/resources", () =>
        problem("cpu_cores_unavailable"),
      ),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    await user.click(await screen.findByRole("button", { name: "Edit resources" }));
    const dialog = await screen.findByRole("dialog");
    await user.selectOptions(within(dialog).getByLabelText("CPU mode"), "shared");
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    const cpu = within(dialog).getByLabelText("CPU (%)");
    await waitFor(() =>
      expect(cpu).toHaveAccessibleDescription(
        "Not enough free CPU cores on the node, or the shared cores would run out.",
      ),
    );
    expect(cpu).toHaveFocus();
  });

  it("M2: shows an error for a field that is not rendered as a form error", async () => {
    signIn();
    serveAdmin(admin({}, false));
    server.use(
      onPatch("/api/application/servers/{server_id}/resources", () =>
        problem("validation_failed", {
          errors: [{ pointer: "/jvm/mode", code: "validation_failed" }],
        }),
      ),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    await user.click(await screen.findByRole("button", { name: "Edit resources" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).queryByLabelText("JVM mode")).not.toBeInTheDocument();
    const ram = within(dialog).getByLabelText("RAM (container, MiB)");
    await user.clear(ram);
    await user.type(ram, "4096");
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    expect(await within(dialog).findByText("Select a JVM mode.")).toBeInTheDocument();
  });

  it("m5: allows dedicated cores without admin.nodes.manage and says the panel checks", async () => {
    const real = permissions.canPerform;
    vi.spyOn(permissions, "canPerform").mockImplementation((user, permission, target) =>
      permission === "admin.nodes.manage" ? false : real(user, permission, target),
    );
    signIn();
    serveAdmin(admin());
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    await user.click(await screen.findByRole("button", { name: "Edit resources" }));
    const dialog = await screen.findByRole("dialog");
    const mode = within(dialog).getByLabelText("CPU mode");
    expect(mode).toHaveAccessibleDescription(/Free cores are shown only with the permission/);
    expect(within(mode).getByRole("option", { name: "Dedicated cores" })).toBeEnabled();
  });

  it("a11y: links the read-only dedicated CPU field to its hint", async () => {
    signIn();
    serveAdmin(admin());
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    await user.click(await screen.findByRole("button", { name: "Edit resources" }));
    const dialog = await screen.findByRole("dialog");
    await user.selectOptions(within(dialog).getByLabelText("CPU mode"), "dedicated");
    expect(within(dialog).getByLabelText("CPU (%)")).toHaveAccessibleDescription(
      "Set by the dedicated cores.",
    );
    const cores = within(dialog).getByRole("spinbutton", { name: "Dedicated cores" });
    // L3: the field can be empty while typing.
    await user.clear(cores);
    expect(cores).toHaveValue(null);
  });

  it("m2: polls an uncertain update at the report pace, not every 2 s", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    signIn();
    let calls = 0;
    server.use(
      onGet("/api/application/servers/{server_id}", () => {
        calls += 1;
        return json(admin({ pending_resource_update: { ...pending, state: "uncertain" } }));
      }),
      clientServerFor(admin({ pending_resource_update: { ...pending, state: "uncertain" } })),
      onGet("/api/application/nodes/{node_id}", () => json(makeResourceNode())),
    );
    renderApp(`/servers/${SERVER_ID}/startup`);
    await screen.findByText(/The node has not confirmed the resource change yet/);
    const before = calls;
    await vi.advanceTimersByTimeAsync(10_000);
    expect(calls).toBe(before);
    await vi.advanceTimersByTimeAsync(25_000);
    expect(calls).toBeGreaterThan(before);
  });
});

describe("node page after the review", () => {
  function serveNode(node = makeResourceNode()) {
    // Two pages of the admin list (SPEC-0005 D22).
    serveAdminServers(
      [
        makeResourceServer({ name: "Lobby" }),
        makeResourceServer({ id: "srv_01jd0000000000000000000002", name: "Survival" }),
      ],
      { pageSize: 1 },
    );
    server.use(onGet("/api/application/nodes/{node_id}", () => json(node)));
  }

  it("m7, L8: loads every page and names the core holder; lists every server (SPEC-0005 D22)", async () => {
    signIn();
    serveNode();
    const { user } = renderApp(`/admin/nodes/${NODE_ID}?tab=servers`);
    const servers = await screen.findByRole("region", { name: "Servers on this node" });
    await within(servers).findByRole("link", { name: "Survival" });
    expect(servers).not.toHaveTextContent(/Only servers you own/);
    await user.click(screen.getByRole("tab", { name: "Overview" }));
    const cores = screen.getByRole("list", { name: "Core map" });
    expect(await within(cores).findByRole("link", { name: "Survival" })).toHaveAttribute(
      "href",
      "/admin/servers/srv_01jd0000000000000000000002",
    );
  });

  it("m3: saves one field although a stored value is outside today's bounds", async () => {
    signIn();
    const node = makeNode({
      settings: {
        disk_overallocation_percent: 0,
        memory_overallocation_percent: 0,
        reserved_shared_cores: 3,
        memory_reserve_mib: 2048,
      },
    });
    serveNode(node);
    const bodies: unknown[] = [];
    server.use(
      onPatch("/api/application/nodes/{node_id}", async ({ request }) => {
        bodies.push(await request.json());
        return json(node);
      }),
    );
    const { user } = renderApp(`/admin/nodes/${NODE_ID}?tab=settings`);
    const disk = await screen.findByLabelText("Disk overallocation (%)");
    await user.clear(disk);
    await user.type(disk, "20");
    await user.click(screen.getByRole("button", { name: "Save settings" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({
      disk_overallocation_percent: 20,
      memory_overallocation_percent: null,
      reserved_shared_cores: null,
      memory_reserve_mib: null,
    });
  });

  it("a11y M2: keeps focus on the save button and keeps typed values across a refetch", async () => {
    signIn();
    const node = makeResourceNode();
    serveNode(node);
    server.use(
      onPatch("/api/application/nodes/{node_id}", () =>
        json({
          ...node,
          settings: {
            disk_overallocation_percent: 25,
            memory_overallocation_percent: 0,
            reserved_shared_cores: 1,
            memory_reserve_mib: 1024,
          },
        }),
      ),
    );
    const { user, queryClient } = renderApp(`/admin/nodes/${NODE_ID}?tab=settings`);
    const disk = await screen.findByLabelText("Disk overallocation (%)");
    await user.clear(disk);
    await user.type(disk, "25");
    const save = screen.getByRole("button", { name: "Save settings" });
    await user.click(save);
    await screen.findByText("The settings were saved.");
    expect(save).toHaveFocus();
    expect(screen.getByLabelText("Disk overallocation (%)")).toBe(disk);

    // An unsaved edit survives a background refetch with other stored values.
    const memory = screen.getByLabelText("Memory overallocation (%)");
    await user.clear(memory);
    await user.type(memory, "50");
    queryClient.setQueryData([...nodeKeys.detail(NODE_ID), "resources"], {
      ...node,
      settings: { ...node.settings, disk_overallocation_percent: 30 },
    });
    await waitFor(() => expect(memory).toHaveValue(50));
  });
});

describe("server page after the review", () => {
  function serveServer(value: Server) {
    server.use(
      onGet("/api/client/servers/{server_id}", () => json(value)),
      onPost("/api/client/servers/{server_id}/console-token", () => problem("node_offline")),
      onGet("/api/application/nodes/{node_id}", () => json(makeResourceNode())),
    );
  }

  it("a11y M4: shows the last exit in the Power card with a link to Resources", async () => {
    signIn();
    serveServer(
      makeResourceServer({
        runtime_state: "offline",
        last_exit: { reason: "out_of_memory", exit_code: 137, occurred_at: "2026-11-23T09:50:00Z" },
      }),
    );
    renderApp(`/servers/${SERVER_ID}`);
    await screen.findByRole("region", { name: "Resources" });
    const summary = screen.getByText(/Last exit: Out of memory/).closest("p");
    expect(summary).not.toBeNull();
    const link = within(summary as HTMLElement).getByRole("link", {
      name: "Details under Resources",
    });
    expect(link).toHaveAttribute("href", "#server-resources");
    expect(document.getElementById("server-resources")).toContainElement(
      screen.getByRole("region", { name: "Resources" }),
    );
    // The summary comes before the console in reading order.
    const power = screen.getByRole("heading", { level: 2, name: "State and controls" });
    expect(
      power.compareDocumentPosition(summary as HTMLElement) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
  });

  it("m8: shows unlimited disk usage without a limit", async () => {
    signIn();
    serveServer(
      makeResourceServer({
        limits: {
          memory_mib: 8192,
          cpu_percent: 400,
          disk_mib: 20_480,
          unlimited: { disk: true, cpu: false },
        },
        resources: {
          ...(makeResourceServer().resources as NonNullable<Server["resources"]>),
          disk_quota_bytes: 0,
        },
      }),
    );
    renderApp(`/servers/${SERVER_ID}`);
    const resources = await screen.findByRole("region", { name: "Resources" });
    expect(resources).toHaveTextContent("6 GiB (no limit)");
    expect(resources).not.toHaveTextContent("of 0 B");
  });

  it("L5, L7: marks identifiers as not translatable and clears the copy status", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    signIn();
    serveServer(makeResourceServer());
    const { user } = renderApp(`/servers/${SERVER_ID}`);
    const resources = await screen.findByRole("region", { name: "Resources" });
    expect(within(resources).getByRole("list", { name: "Arguments" })).toHaveAttribute(
      "translate",
      "no",
    );
    expect(within(resources).getByText("srv-01jd0000000000000000000001:25565")).toHaveAttribute(
      "translate",
      "no",
    );
    vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
    await user.click(within(resources).getByRole("button", { name: "Copy the bridge address" }));
    expect(within(resources).getByText("Copied")).toBeInTheDocument();
    await vi.advanceTimersByTimeAsync(3500);
    await waitFor(() => expect(within(resources).queryByText("Copied")).not.toBeInTheDocument());
  });
});

describe("create form after the review", () => {
  function serveForm() {
    serveAdminServers(
      [
        makeServer({ name: "No bridge" }),
        makeResourceServer({
          id: "srv_01jd0000000000000000000005",
          name: "Backend",
          bridge_address: "srv-01jd0000000000000000000005:25565",
        }),
      ],
      { pageSize: 1 },
    );
    server.use(
      onGet("/api/application/nodes", () =>
        json({ data: [makeResourceNode()], next_cursor: null }),
      ),
      onGet("/api/application/nodes/{node_id}", () => json(makeResourceNode())),
    );
    serveEggs([
      makeEggRecord({
        definition: makePaperDefinition({
          name: "Velocity",
          install: null,
          config_files: [],
          variables: [
            makeVariable({
              env_name: "BACKEND_ADDRESS",
              name: "Backend address",
              default: "",
              rules: {
                type: "string",
                required: false,
                min_length: null,
                max_length: 128,
                patterns: [],
                minimum: null,
                maximum: null,
                true_value: null,
                false_value: null,
                values: [],
              },
            }),
          ],
        }),
      }),
    ]);
  }

  it("m7, M3: offers backends from every page of the admin list (SPEC-0005 D22)", async () => {
    signIn();
    serveForm();
    const { user } = renderApp("/admin/servers/new");
    await screen.findByRole("option", { name: "node-1" });
    await user.selectOptions(screen.getByLabelText("Node"), "node-1");
    const picker = await screen.findByLabelText("Fill from a server on this node");
    await waitFor(() =>
      expect(within(picker).getByRole("option", { name: /Backend/ })).toBeInTheDocument(),
    );
    expect(picker).not.toHaveAccessibleDescription(/Only servers you own/);
  });

  it("a11y M3: links hints of the container port and the dedicated CPU field", async () => {
    signIn();
    serveForm();
    const { user } = renderApp("/admin/servers/new");
    await screen.findByRole("option", { name: "node-1" });
    await user.selectOptions(screen.getByLabelText("Node"), "node-1");
    expect(await screen.findByLabelText("Container port")).toHaveAccessibleDescription(
      /The port the game listens on inside the container/,
    );
    const mode = screen.getByLabelText("CPU mode");
    await waitFor(() =>
      expect(within(mode).getByRole("option", { name: "Dedicated cores" })).toBeEnabled(),
    );
    await user.selectOptions(mode, "dedicated");
    expect(screen.getByLabelText("CPU (%)")).toHaveAccessibleDescription(
      "Set by the dedicated cores.",
    );
  });

  it("M2: shows an error for a hidden field as a form error", async () => {
    signIn();
    serveForm();
    server.use(
      onPost("/api/application/servers", () =>
        problem("validation_failed", {
          errors: [{ pointer: "/confirm_unlimited_cpu_contention", code: "validation_failed" }],
        }),
      ),
    );
    const { user } = renderApp("/admin/servers/new");
    await user.type(await screen.findByLabelText("Name"), "Proxy");
    await user.selectOptions(screen.getByLabelText("Node"), "node-1");
    await screen.findByLabelText("Backend address");
    await user.click(screen.getByRole("button", { name: "Create server" }));
    expect(
      await screen.findByText("Confirm the contention with servers that have unlimited CPU."),
    ).toBeInTheDocument();
  });

  it("L4: the whole checkbox row, label included, toggles the box", async () => {
    signIn();
    serveForm();
    const { user } = renderApp("/admin/servers/new");
    const box = await screen.findByLabelText("Unlimited disk");
    const label = box.closest("label");
    expect(label).not.toBeNull();
    if (label !== null) await user.click(label);
    expect(box).toBeChecked();
  });
});
