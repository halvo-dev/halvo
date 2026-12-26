// SPEC-0004 AC-36 (TASK-0034): CPU mode and dedicated cores, JVM settings,
// unlimited flags, 422 pointer mapping and the Velocity backend picker of the
// admin create form. The form never computes a heap.
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { EggRecord, Node, Schemas } from "@/lib/api";
import * as permissions from "@/lib/permissions";
import {
  makeEggRecord,
  makePaperDefinition,
  makeResourceNode,
  makeResourceServer,
  makeServer,
  makeVariable,
} from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { serveEggs } from "@/test/eggs";
import { server } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const NODE_ID = "node_01jd0000000000000000000001";

function velocityEgg(): EggRecord {
  return makeEggRecord({
    id: "egg_01jd0000000000000000000005",
    definition: makePaperDefinition({
      name: "Velocity",
      runtime: "jvm",
      images: [{ label: "Java 21", ref: "ghcr.io/pterodactyl/yolks:java_21", java_major: 21 }],
      startup: [{ label: "Default", argv: ["java", "{{JVM_OPTS}}", "-jar", "velocity.jar"] }],
      install: null,
      config_files: [],
      variables: [
        makeVariable({
          env_name: "BACKEND_ADDRESS",
          name: "Backend address",
          description: "host:port of the backend server.",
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
  });
}

function serveAll(node: Node = makeResourceNode()) {
  serveAdminServers([
    makeResourceServer({ name: "Lobby" }),
    makeResourceServer({
      id: "srv_01jd0000000000000000000007",
      name: "Elsewhere",
      node_id: "node_01jd0000000000000000000002",
      bridge_address: "srv-01jd0000000000000000000007:25565",
    }),
  ]);
  server.use(
    onGet("/api/application/nodes", () =>
      json({
        data: [node, makeResourceNode({ id: "node_01jd0000000000000000000002", name: "node-2" })],
        next_cursor: null,
      }),
    ),
    onGet("/api/application/nodes/{node_id}", ({ params }) =>
      json(
        params.node_id === NODE_ID
          ? node
          : makeResourceNode({ id: params.node_id, cpu_cores: null }),
      ),
    ),
  );
  serveEggs([velocityEgg()]);
}

function captureCreate(answer?: () => ReturnType<typeof problem>) {
  const bodies: Schemas["ServerCreateRequest"][] = [];
  server.use(
    onPost("/api/application/servers", async ({ request }) => {
      bodies.push(await request.json());
      if (answer !== undefined) return answer();
      return json(makeServer({ id: "srv_01jd0000000000000000000042" }), 201);
    }),
    // Only the created server; the picker's reads fall through to serveAdminServers.
    onGet("/api/client/servers/{server_id}", ({ params }) =>
      params.server_id === "srv_01jd0000000000000000000042"
        ? json(makeServer({ id: params.server_id }))
        : undefined,
    ),
    onPost("/api/client/servers/{server_id}/console-token", () => problem("node_offline")),
  );
  return bodies;
}

async function start(user: ReturnType<typeof renderApp>["user"], node = "node-1") {
  await user.type(await screen.findByLabelText("Name"), "Proxy");
  await user.selectOptions(screen.getByLabelText("Node"), node);
  await screen.findByLabelText("JVM mode");
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("/admin/servers/new resources (SPEC-0004 AC-36)", () => {
  // AC: SPEC-0004 AC-36
  it("creates a dedicated-core JVM server with a profile and extra flags", async () => {
    signIn();
    serveAll();
    const bodies = captureCreate();
    const { user } = renderApp("/admin/servers/new");
    await start(user);

    const mode = screen.getByLabelText("CPU mode");
    await waitFor(() =>
      expect(mode).toHaveAccessibleDescription(
        "Up to 2 of 4 physical cores can become dedicated (1 stay for shared servers). The panel checks the rest when you save.",
      ),
    );
    await user.selectOptions(mode, "dedicated");
    const cores = screen.getByLabelText("Dedicated cores");
    // 3 cores are not held; 1 stays for shared servers (D46, m4).
    expect(cores).toHaveAttribute("max", "2");
    await user.clear(cores);
    await user.type(cores, "2");
    expect(screen.getByLabelText("CPU (%)")).toHaveValue(200);

    await user.selectOptions(screen.getByLabelText("JVM mode"), "profile");
    await user.selectOptions(screen.getByLabelText("JVM profile"), "g1-aikar-large");
    await user.type(screen.getByLabelText("Extra JVM flags"), "-Dfile.encoding=UTF-8");
    await user.click(screen.getByRole("button", { name: "Create server" }));

    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toMatchObject({
      limits: { memory_mib: 1024, cpu_percent: 200, disk_mib: 2048 },
      cpu: { mode: "dedicated", dedicated_cores: 2 },
      jvm: { mode: "profile", profile: "g1-aikar-large", extra_flags: ["-Dfile.encoding=UTF-8"] },
    });
    expect(bodies[0]).not.toHaveProperty("confirm_unlimited_cpu_contention");
  });

  // AC: SPEC-0004 AC-36
  it("says the heap is computed after creation and never shows a computed heap", async () => {
    signIn();
    serveAll();
    const { user } = renderApp("/admin/servers/new");
    await start(user);
    expect(
      screen.getByText(/The heap and the profile are computed after creation/),
    ).toBeInTheDocument();
    expect(screen.getByText(/the Java heap is computed after creation/)).toBeInTheDocument();
    await user.clear(screen.getByLabelText("RAM (container, MiB)"));
    await user.type(screen.getByLabelText("RAM (container, MiB)"), "8192");
    // No number derived from the RAM appears (6963 would be the G1 heap of 8192).
    expect(document.body.textContent).not.toMatch(/6963|6\.8 GiB/);
  });

  // AC: SPEC-0004 AC-36
  it("disables dedicated cores with a reason when the node has none free or no topology", async () => {
    signIn();
    const full = makeResourceNode({
      cpu_cores: (makeResourceNode().cpu_cores ?? []).map((core) => ({
        ...core,
        server_id: "srv_01jd0000000000000000000002",
        desired: true,
      })),
    });
    serveAll(full);
    const { user } = renderApp("/admin/servers/new");
    await start(user);
    const mode = screen.getByLabelText("CPU mode");
    await waitFor(() =>
      expect(mode).toHaveAccessibleDescription(
        "Dedicated cores are not available: no core is free beyond the 1 kept for shared servers.",
      ),
    );
    expect(within(mode).getByRole("option", { name: "Dedicated cores" })).toBeDisabled();

    await user.selectOptions(screen.getByLabelText("Node"), "node-2");
    await waitFor(() =>
      expect(mode).toHaveAccessibleDescription(
        "Dedicated cores are not available: the node has not reported its cores yet.",
      ),
    );
  });

  it.each([
    ["/cpu/dedicated_cores", "Dedicated cores"],
    ["/jvm/extra_flags/0", "Extra JVM flags"],
    ["/jvm/mode", "JVM mode"],
    ["/limits/unlimited/cpu", "Unlimited CPU"],
    ["/limits/memory_mib", "RAM (container, MiB)"],
  ] as const)("maps the 422 pointer %s to %s", async (pointer, label) => {
    signIn();
    serveAll();
    captureCreate(() =>
      problem("validation_failed", { errors: [{ pointer, code: "validation_failed" }] }),
    );
    const { user } = renderApp("/admin/servers/new");
    await start(user);
    if (pointer === "/cpu/dedicated_cores") {
      await waitFor(() =>
        expect(
          within(screen.getByLabelText("CPU mode")).getByRole("option", {
            name: "Dedicated cores",
          }),
        ).toBeEnabled(),
      );
      await user.selectOptions(screen.getByLabelText("CPU mode"), "dedicated");
    }
    await user.click(screen.getByRole("button", { name: "Create server" }));
    const field = await screen.findByLabelText(label);
    await waitFor(() => expect(field).toHaveAttribute("aria-invalid", "true"));
    await waitFor(() => expect(field).toHaveFocus());
  });

  it.each([
    ["cpu_cores_unavailable", "CPU mode"],
    ["node_capacity_exceeded", "RAM (container, MiB)"],
    ["disk_allocation_exceeded", "Disk (MiB)"],
  ] as const)("shows %s on %s", async (code, label) => {
    signIn();
    serveAll();
    captureCreate(() => problem(code));
    const { user } = renderApp("/admin/servers/new");
    await start(user);
    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() =>
      expect(screen.getByLabelText(label)).toHaveAttribute("aria-invalid", "true"),
    );
  });

  // AC: SPEC-0004 AC-36
  it("checks extra flags on the client", async () => {
    signIn();
    serveAll();
    const bodies = captureCreate();
    const { user } = renderApp("/admin/servers/new");
    await start(user);
    await user.type(screen.getByLabelText("Extra JVM flags"), "--add-opens");
    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() =>
      expect(screen.getByLabelText("Extra JVM flags")).toHaveAccessibleDescription(
        /Line 1: a flag starts with -X or -D and has no spaces\./,
      ),
    );
    expect(bodies).toHaveLength(0);
  });

  // AC: SPEC-0004 AC-36
  it("sends unlimited flags and the contention confirmation", async () => {
    signIn();
    serveAll();
    const bodies = captureCreate();
    const { user } = renderApp("/admin/servers/new");
    await start(user);
    await user.click(screen.getByLabelText("Unlimited disk"));
    await user.click(screen.getByLabelText("Unlimited CPU"));
    await user.click(
      screen.getByLabelText(
        "I accept that servers with unlimited CPU and dedicated cores compete on this node",
      ),
    );
    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toMatchObject({
      limits: { unlimited: { disk: true, cpu: true } },
      confirm_unlimited_cpu_contention: true,
    });
  });

  // AC: SPEC-0004 AC-36
  it("hides the unlimited flags without admin.servers.unlimited (S-01: hidden only)", async () => {
    const real = permissions.canPerform;
    vi.spyOn(permissions, "canPerform").mockImplementation((user, permission, target) =>
      permission === "admin.servers.unlimited" ? false : real(user, permission, target),
    );
    signIn();
    serveAll();
    const bodies = captureCreate();
    const { user } = renderApp("/admin/servers/new");
    await start(user);
    expect(screen.queryByLabelText("Unlimited disk")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Unlimited CPU")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.limits).not.toHaveProperty("unlimited");
  });

  // AC: SPEC-0004 AC-36
  it("fills BACKEND_ADDRESS from a server on the same node (Velocity backend picker)", async () => {
    signIn();
    serveAll();
    const bodies = captureCreate();
    const { user } = renderApp("/admin/servers/new");
    await start(user);
    const picker = screen.getByLabelText("Fill from a server on this node");
    await waitFor(() =>
      expect(
        within(picker)
          .getAllByRole("option")
          .map((option) => option.textContent),
      ).toEqual(["Choose a backend server", "Lobby"]),
    );
    await user.selectOptions(picker, "Lobby");
    // The bridge address is read from the picked server (SPEC-0005 D22 list has none).
    await waitFor(() =>
      expect(screen.getByLabelText("Backend address")).toHaveValue(
        "srv-01jd0000000000000000000001:25565",
      ),
    );
    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.variables).toEqual([
      { env_name: "BACKEND_ADDRESS", value: "srv-01jd0000000000000000000001:25565" },
    ]);
  });

  // AC: SPEC-0004 AC-36
  // AC: SPEC-0004 AC-37
  it("is operable with the keyboard in a logical order (AC-37 W)", async () => {
    signIn();
    serveAll();
    const { user } = renderApp("/admin/servers/new");
    await start(user);
    const mode = screen.getByLabelText("CPU mode");
    mode.focus();
    await user.tab();
    expect(screen.getByLabelText("RAM (container, MiB)")).toHaveFocus();
    await user.tab();
    expect(screen.getByLabelText("CPU (%)")).toHaveFocus();
    await user.tab();
    expect(screen.getByLabelText("Disk (MiB)")).toHaveFocus();
    // Task: TASK-0314 AC-03 (the advanced resource settings sit in the limits disclosure)
    const unlimitedDisk = screen.getByLabelText("Unlimited disk");
    expect(unlimitedDisk.closest("details")).not.toBeNull();
    expect(screen.getByLabelText("JVM mode").closest("details")).toBe(
      unlimitedDisk.closest("details"),
    );
    unlimitedDisk.focus();
    expect(unlimitedDisk).toHaveFocus();
    await user.tab();
    expect(screen.getByLabelText("Unlimited CPU")).toHaveFocus();
    await user.tab();
    expect(screen.getByLabelText("JVM mode")).toHaveFocus();
    await user.tab();
    expect(screen.getByLabelText("Extra JVM flags")).toHaveFocus();
  });
});

describe("/admin/servers/new container limits (TASK-0592)", () => {
  const settings: Schemas["NodeSettings"] = {
    disk_overallocation_percent: 0,
    memory_overallocation_percent: 0,
    reserved_shared_cores: 1,
    memory_reserve_mib: 1024,
    pids: 700,
  };

  // Task: TASK-0592 AC-01
  it("shows the chosen node's defaults and sends only the fields that are set", async () => {
    signIn();
    serveAll(makeResourceNode({ settings }));
    const bodies = captureCreate();
    const { user } = renderApp("/admin/servers/new");
    await start(user);
    const pids = screen.getByLabelText("Process limit (with threads)");
    await waitFor(() =>
      expect(pids).toHaveAccessibleDescription(/follows its node, currently 700/),
    );
    const swap = screen.getByLabelText("Swap (MiB)");
    expect(swap).toHaveAccessibleDescription(/0 turns swap off.*-1 allows unlimited swap/);
    await user.clear(swap);
    await user.type(swap, "-1");
    await user.click(screen.getByRole("button", { name: "Add label" }));
    await user.type(await screen.findByLabelText("Label name"), "team");
    await user.click(screen.getByLabelText("Unlimited disk"));
    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.limits).toEqual({
      memory_mib: 1024,
      cpu_percent: 100,
      disk_mib: 2048,
      swap_mib: -1,
      unlimited: { cpu: false, disk: true },
    });
    expect(bodies[0]?.container_settings).toEqual({ docker_labels: [{ key: "team", value: "" }] });
  });

  // Task: TASK-0592 AC-01
  it("sends no container setting that was left alone", async () => {
    signIn();
    serveAll();
    const bodies = captureCreate();
    const { user } = renderApp("/admin/servers/new");
    await start(user);
    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.limits).toEqual({ memory_mib: 1024, cpu_percent: 100, disk_mib: 2048 });
    expect(bodies[0]).not.toHaveProperty("container_settings");
  });

  // Task: TASK-0592 AC-01
  it("opens the closed limits at a refused value and maps the panel's pointers", async () => {
    signIn();
    serveAll();
    const bodies = captureCreate(() =>
      problem("validation_failed", {
        errors: [{ pointer: "/container_settings/docker_labels/0/key", code: "validation_failed" }],
      }),
    );
    const { user } = renderApp("/admin/servers/new");
    await start(user);
    const size = screen.getByLabelText("Size of /tmp (MiB)");
    const disclosure = size.closest("details");
    await user.type(size, "4097");
    disclosure?.removeAttribute("open");
    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() => expect(size).toHaveFocus());
    expect(disclosure).toHaveAttribute("open");
    expect(size).toHaveAccessibleDescription(/Enter a whole number from 1 to 4,096\./);
    expect(bodies).toHaveLength(0);

    await user.clear(size);
    await user.click(screen.getByRole("button", { name: "Add label" }));
    const name = await screen.findByLabelText("Label name");
    await user.type(name, "team");
    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() => expect(name).toHaveFocus());
    expect(name).toHaveAccessibleDescription(/The panel refused this label/);
  });

  // Task: TASK-0592 AC-01
  it("explains a node that is too old, and automatic placement without a suitable node", async () => {
    signIn();
    serveAll(makeResourceNode({ tags: ["eu"] }));
    captureCreate(() => problem("feature_unavailable"));
    const { user } = renderApp("/admin/servers/new");
    await start(user);
    const pids = screen.getByLabelText("Process limit (with threads)");
    await user.type(pids, "900");
    await user.click(screen.getByRole("button", { name: "Create server" }));
    expect(
      await screen.findByText(/The daemon of this node is too old for the container limits/),
    ).toBeInTheDocument();

    await user.click(screen.getByLabelText("Automatically on a node with matching tags"));
    await user.type(screen.getByLabelText(/Node tags/), "eu");
    expect(pids).toHaveAccessibleDescription(/^Empty: the server follows its node\. Once set/);
    await user.click(screen.getByRole("button", { name: "Create server" }));
    expect(
      await screen.findByText(/No suitable node can apply the container limits/),
    ).toBeInTheDocument();
  });
});
