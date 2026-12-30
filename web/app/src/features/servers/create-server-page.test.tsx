import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Schemas } from "@/lib/api";
import {
  makeAllocation,
  makeEggRecord,
  makeNode,
  makeServer,
  makeTestEggDefinition,
  makeUser,
  PAPER_EGG_ID,
  TEST_EGG_ID,
} from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { serveEggs } from "@/test/eggs";
import { server } from "@/test/msw";

const testEgg = makeEggRecord({
  id: TEST_EGG_ID,
  version: 1,
  definition: makeTestEggDefinition(),
  source: null,
});
const paper = makeEggRecord();

function serveNodes() {
  server.use(
    onGet("/api/application/nodes/{node_id}", ({ params }) =>
      json(makeNode({ id: params.node_id })),
    ),
    onGet("/api/application/servers", () => json({ data: [], next_cursor: null })),
    onGet("/api/application/nodes/{node_id}/allocations", ({ params }) =>
      json({ data: [makeAllocation({ node_id: params.node_id })], next_cursor: null }),
    ),
    onGet("/api/application/nodes", () =>
      json({
        data: [
          makeNode(),
          makeNode({ id: "node_01jd0000000000000000000002", name: "node-2", status: "offline" }),
        ],
        next_cursor: null,
      }),
    ),
  );
}

function capture() {
  const bodies: Schemas["ServerCreateRequest"][] = [];
  const keys: (string | null)[] = [];
  return { bodies, keys };
}

async function fill(user: ReturnType<typeof renderApp>["user"], name: string) {
  await user.type(await screen.findByLabelText("Name"), name);
  await user.selectOptions(await screen.findByLabelText("Node"), "node-1");
}

describe("/admin/servers/new (SPEC-0001 AC-46, SPEC-0002 AC-37)", () => {
  // TASK-0211 AC-02: explicit selection, held ports, and the intentional
  // bridge-only choice from SPEC-0005 D5.
  it("offers only free unheld ports, sends a primary, and resets it on node change", async () => {
    signIn();
    serveNodes();
    serveEggs([testEgg]);
    const seen = capture();
    server.use(
      onGet("/api/application/nodes/{node_id}/allocations", ({ params }) =>
        json({
          data: [
            makeAllocation({ node_id: params.node_id }),
            makeAllocation({
              id: "alloc_01jd0000000000000000000002",
              port: 25566,
              held_by_server_id: "srv_01jd0000000000000000000001",
            }),
          ],
          next_cursor: null,
        }),
      ),
      onPost("/api/application/servers", async ({ request }) => {
        seen.bodies.push(await request.json());
        return problem("node_full");
      }),
    );
    const { user } = renderApp("/admin/servers/new");
    await fill(user, "Lobby");
    await screen.findByRole("option", { name: "203.0.113.5:25565" });
    expect(screen.queryByRole("option", { name: "203.0.113.5:25566" })).not.toBeInTheDocument();
    await user.selectOptions(
      screen.getByLabelText("Host port"),
      "alloc_01jd0000000000000000000001",
    );
    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() => expect(seen.bodies).toHaveLength(1));
    expect(seen.bodies[0]?.allocations).toEqual({
      primary_id: "alloc_01jd0000000000000000000001",
      additional_ids: [],
    });
    await user.selectOptions(screen.getByLabelText("Node"), "node_01jd0000000000000000000002");
    expect(screen.getByLabelText("Host port")).toHaveValue("auto");
    await user.selectOptions(screen.getByLabelText("Host port"), "none");
    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() => expect(seen.bodies).toHaveLength(2));
    expect(seen.bodies[1]).not.toHaveProperty("allocations");
    expect(seen.bodies[1]?.node_id).toBe("node_01jd0000000000000000000002");
  });

  it("explains allocation load failures and empty pools with a retry and manage link", async () => {
    signIn();
    serveNodes();
    serveEggs([testEgg]);
    server.use(
      onGet("/api/application/nodes/{node_id}/allocations", () => problem("feature_unavailable")),
    );
    const { user } = renderApp("/admin/servers/new");
    await fill(user, "Lobby");
    expect(
      await screen.findByText("Host ports could not be loaded. Try refreshing the ports."),
    ).toBeInTheDocument();
    server.use(
      onGet("/api/application/nodes/{node_id}/allocations", () =>
        json({ data: [], next_cursor: null }),
      ),
    );
    await user.click(screen.getByRole("button", { name: "Refresh ports" }));
    expect(
      await screen.findByText(
        "No free host ports are available on this node. Add allocations or select another node.",
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Manage node allocations" })).toHaveAttribute(
      "href",
      "/admin/nodes/node_01jd0000000000000000000001/allocations",
    );
  });

  it("announces loading free ports and reads every page before offering explicit choices", async () => {
    signIn();
    serveNodes();
    serveEggs([testEgg]);
    let release: (() => void) | undefined;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    server.use(
      onGet("/api/application/nodes/{node_id}/allocations", async ({ request }) => {
        await gate;
        return new URL(request.url).searchParams.has("cursor")
          ? json({ data: [makeAllocation()], next_cursor: null })
          : json({ data: [], next_cursor: "next-free-page" });
      }),
    );
    const { user } = renderApp("/admin/servers/new");
    await fill(user, "Lobby");
    expect(await screen.findByText("Loading free host ports…")).toBeInTheDocument();
    release?.();
    expect(await screen.findByRole("option", { name: "203.0.113.5:25565" })).toBeInTheDocument();
  });

  it("allows automatic assignment without node-management permission and never lists the pool", async () => {
    signIn(
      makeUser({ root_admin: false }),
      ["admin.servers.create", "admin.nodes.read", "admin.eggs.read"].map((permission) => ({
        permission,
        scope: { all: true, node_ids: [] },
      })),
    );
    serveNodes();
    serveEggs([testEgg]);
    let poolReads = 0;
    const seen = capture();
    server.use(
      onGet("/api/application/nodes/{node_id}/allocations", () => {
        poolReads++;
        return problem("forbidden");
      }),
      onPost("/api/application/servers", async ({ request }) => {
        seen.bodies.push(await request.json());
        return problem("node_full");
      }),
    );
    const { user } = renderApp("/admin/servers/new");
    await fill(user, "Lobby");
    expect(
      await screen.findByText(/Choosing a specific port requires permission/),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Refresh ports" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() => expect(seen.bodies).toHaveLength(1));
    expect(seen.bodies[0]?.allocations).toMatchObject({ auto: { count: 1 } });
    expect(poolReads).toBe(0);
  });

  // AC: SPEC-0006 AC-29
  it("marks free addresses from a backup in the primary port selector", async () => {
    signIn();
    serveNodes();
    serveEggs([testEgg]);
    server.use(
      onGet("/api/application/backups/{backup_id}/description", () =>
        json({
          format: "halvo.server-description/v1" as const,
          name: "Restored lobby",
          egg_id: TEST_EGG_ID,
          egg_version: 1,
          image_label: "m1",
          startup_label: "Default",
          variables: [],
          limits: {
            memory_mib: 1024,
            cpu_percent: 100,
            disk_mib: 2048,
            unlimited: { cpu: false, disk: false },
          },
          container_port: 25565,
          allocations: ["203.0.113.5:25565"],
          created_at: "2026-11-01T10:00:00Z",
        }),
      ),
    );
    const { user } = renderApp("/admin/servers/new?from_backup=bkp_01jd0000000000000000000009");
    await screen.findByRole("option", { name: "node-1" });
    await user.selectOptions(await screen.findByLabelText("Node"), "node-1");
    expect(
      await screen.findByRole("option", { name: "203.0.113.5:25565 (from backup)" }),
    ).toBeInTheDocument();
  });

  it.each(["allocation_in_use", "auto_allocation_unavailable"] as const)(
    "focuses the host port after %s and preserves the form",
    async (code) => {
      signIn();
      serveNodes();
      serveEggs([testEgg]);
      server.use(onPost("/api/application/servers", () => problem(code)));
      const { user } = renderApp("/admin/servers/new");
      await fill(user, "Lobby");
      await user.click(screen.getByRole("button", { name: "Create server" }));
      await waitFor(() => expect(screen.getByLabelText("Host port")).toHaveFocus());
      expect(screen.getByLabelText("Host port")).toHaveAttribute("aria-invalid", "true");
      expect(screen.getByLabelText("Name")).toHaveValue("Lobby");
      expect(screen.getByLabelText("Host port")).toHaveAccessibleDescription(
        /No usable host port is available/,
      );
    },
  );

  // AC: SPEC-0002 AC-37
  it("creates a server from the first egg with egg: egg_id and egg_id (D30) and opens it", async () => {
    signIn();
    serveNodes();
    serveEggs([testEgg, paper]);
    const seen = capture();
    server.use(
      onPost("/api/application/servers", async ({ request }) => {
        seen.bodies.push(await request.json());
        seen.keys.push(request.headers.get("Idempotency-Key"));
        return json(
          makeServer({ id: "srv_01jd0000000000000000000042", provisioning: "pending" }),
          201,
        );
      }),
      onGet("/api/client/servers/{server_id}", ({ params }) =>
        json(
          makeServer({ id: params.server_id, provisioning: "pending", runtime_state: "unknown" }),
        ),
      ),
      onPost("/api/client/servers/{server_id}/console-token", () => problem("node_offline")),
    );
    const { user, router } = renderApp("/admin/servers/new");

    await fill(user, "Lobby");
    await waitFor(() => expect(screen.getByLabelText("Egg")).toHaveValue(TEST_EGG_ID));
    expect(await screen.findByLabelText("Container port")).toHaveValue(25565);
    expect(screen.getByText("This egg has no install script.")).toBeInTheDocument();
    await user.clear(screen.getByLabelText("RAM (container, MiB)"));
    await user.type(screen.getByLabelText("RAM (container, MiB)"), "2048");
    await user.click(screen.getByRole("button", { name: "Create server" }));

    await screen.findByRole("heading", { level: 1, name: "Lobby" });
    expect(router.state.location.pathname).toBe("/servers/srv_01jd0000000000000000000042");
    expect(seen.bodies[0]).toEqual({
      name: "Lobby",
      node_id: "node_01jd0000000000000000000001",
      allocations: {
        auto: { ip: null, port_start: null, port_end: null, dedicated_ip: false, count: 1 },
      },
      egg: "egg_id",
      egg_id: TEST_EGG_ID,
      limits: { memory_mib: 2048, cpu_percent: 100, disk_mib: 2048 },
      image_label: "m1",
      startup_label: "Default",
      container_port: 25565,
      variables: [],
      skip_install: false,
    });
    expect(seen.keys[0]).toMatch(/^[0-9a-f-]{36}$/);
  });

  // AC: SPEC-0002 AC-37
  it("offers image, startup, port, skip install and one field per variable by rule type", async () => {
    signIn();
    serveNodes();
    serveEggs([testEgg, paper]);
    const seen = capture();
    server.use(
      onPost("/api/application/servers", async ({ request }) => {
        seen.bodies.push(await request.json());
        return problem("node_full");
      }),
    );
    const { user } = renderApp("/admin/servers/new");
    await fill(user, "Survival");
    await user.selectOptions(await screen.findByLabelText("Egg"), "Paper");

    // Selects from the egg; defaults are the first entries and default_port.
    const image = await screen.findByLabelText("Image");
    expect(
      within(image)
        .getAllByRole("option")
        .map((o) => o.textContent),
    ).toEqual(["Java 21", "Java 17"]);
    await user.selectOptions(image, "Java 17");
    await user.selectOptions(screen.getByLabelText("Startup command"), "Aikar flags");
    expect(screen.getByLabelText("Container port")).toHaveValue(25565);
    await user.click(screen.getByLabelText("Skip the install script"));

    // string: text with length and pattern hints; integer: number with bounds;
    // boolean: a switch for the two literals; enum: a select.
    const jar = screen.getByLabelText("Server jar file");
    expect(jar).toHaveValue("server.jar");
    expect(jar).toHaveAccessibleDescription(/Text, 5 to 64 characters, pattern \\\.jar\$/);
    expect(jar).toHaveAccessibleDescription(
      /Admin only: the server owner can see but not change it/,
    );
    expect(screen.getByLabelText("Max players")).toHaveAccessibleDescription(
      /Whole number, 1 to 500, optional/,
    );
    const eula = screen.getByRole("switch", { name: "Accept EULA" });
    expect(eula).not.toBeChecked();
    await user.click(eula);
    expect(eula).toHaveAttribute("aria-checked", "true");
    const build = screen.getByLabelText("Build type");
    expect(
      within(build)
        .getAllByRole("option")
        .map((o) => o.textContent),
    ).toEqual(["stable", "experimental"]);
    await user.selectOptions(build, "experimental");
    const rcon = screen.getByLabelText("RCON password");
    expect(rcon).toHaveAccessibleDescription(/Admin only: hidden from the server owner/);
    await user.type(rcon, "s3cret");
    await user.clear(screen.getByLabelText("Container port"));
    await user.type(screen.getByLabelText("Container port"), "25570");

    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() => expect(seen.bodies).toHaveLength(1));
    expect(seen.bodies[0]).toMatchObject({
      egg: "egg_id",
      egg_id: PAPER_EGG_ID,
      image_label: "Java 17",
      startup_label: "Aikar flags",
      container_port: 25570,
      skip_install: true,
      variables: [
        { env_name: "SERVER_JARFILE", value: "server.jar" },
        { env_name: "MAX_PLAYERS", value: "20" },
        { env_name: "MINECRAFT_EULA", value: "true" },
        { env_name: "BUILD_TYPE", value: "experimental" },
        { env_name: "RCON_PASSWORD", value: "s3cret" },
      ],
    });
    // Hidden values never go into the URL or browser storage (S-13).
    expect(window.location.href).not.toContain("s3cret");
    expect(JSON.stringify({ ...window.localStorage, ...window.sessionStorage })).not.toContain(
      "s3cret",
    );
  });

  // AC: SPEC-0002 AC-37
  it("checks variable values on the client with the egg's rules and focuses the first", async () => {
    signIn();
    serveNodes();
    serveEggs([paper]);
    let posted = false;
    server.use(
      onPost("/api/application/servers", () => {
        posted = true;
        return problem("internal");
      }),
    );
    const { user } = renderApp("/admin/servers/new");
    await fill(user, "Survival");
    const jar = await screen.findByLabelText("Server jar file");
    await user.clear(jar);
    await user.type(jar, "a.jr");
    const players = screen.getByLabelText("Max players");
    await user.clear(players);
    await user.type(players, "501");
    await user.click(screen.getByRole("button", { name: "Create server" }));

    expect(jar).toHaveAttribute("aria-invalid", "true");
    expect(jar).toHaveAccessibleDescription(/Enter at least 5 characters\./);
    expect(players).toHaveAccessibleDescription(/Enter a number of at most 500\./);
    await waitFor(() => expect(jar).toHaveFocus());
    expect(posted).toBe(false);

    // An empty optional value is allowed; an empty required one is not.
    await user.clear(players);
    await user.clear(jar);
    await user.click(screen.getByRole("button", { name: "Create server" }));
    expect(jar).toHaveAccessibleDescription(/Enter a value; this variable is required\./);
    expect(players).not.toHaveAttribute("aria-invalid", "true");
  });

  // AC: SPEC-0001 AC-46
  // AC: SPEC-0002 AC-37
  it("leaves rule patterns to the panel: a catastrophic pattern is sent, not run (422 on the field)", async () => {
    signIn();
    serveNodes();
    const evil = makeEggRecord({
      definition: {
        ...paper.definition,
        variables: [
          {
            ...(paper.definition.variables[0] as Schemas["EggVariable"]),
            rules: {
              ...(paper.definition.variables[0] as Schemas["EggVariable"]).rules,
              min_length: null,
              max_length: null,
              patterns: ["(a+)+$"],
            },
          },
        ],
      },
    });
    serveEggs([evil]);
    const bodies: Schemas["ServerCreateRequest"][] = [];
    server.use(
      onPost("/api/application/servers", async ({ request }) => {
        bodies.push(await request.json());
        return problem("validation_failed", {
          errors: [{ pointer: "/variables/0/value", code: "validation_failed" }],
        });
      }),
    );
    const { user } = renderApp("/admin/servers/new");
    await fill(user, "Survival");
    const jar = await screen.findByLabelText("Server jar file");
    // The pattern is shown as a hint only.
    expect(jar).toHaveAccessibleDescription(/pattern \(a\+\)\+\$/);
    await user.clear(jar);
    await user.click(jar);
    await user.paste(`${"a".repeat(40)}!`);
    await user.click(screen.getByRole("button", { name: "Create server" }));

    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.variables).toEqual([
      { env_name: "SERVER_JARFILE", value: `${"a".repeat(40)}!` },
    ]);
    await waitFor(() =>
      expect(jar).toHaveAccessibleDescription(/This value is not accepted by the egg's rules\./),
    );
  });

  // AC: SPEC-0001 AC-46
  // AC: SPEC-0002 AC-37
  it("maps the server's 422 pointers /variables/<i>/… and /variables to the right fields", async () => {
    signIn();
    serveNodes();
    serveEggs([paper]);
    server.use(
      onPost("/api/application/servers", () =>
        problem("validation_failed", {
          errors: [
            { pointer: "/variables/3/value", code: "validation_failed" },
            { pointer: "/variables/1/env_name", code: "validation_failed" },
            { pointer: "/variables", code: "validation_failed" },
            { pointer: "/container_port", code: "validation_failed" },
            { pointer: "/egg_id", code: "validation_failed" },
          ],
        }),
      ),
    );
    const { user } = renderApp("/admin/servers/new");
    await fill(user, "Survival");
    await screen.findByLabelText("Server jar file");
    await user.click(screen.getByRole("button", { name: "Create server" }));

    const build = screen.getByLabelText("Build type");
    await waitFor(() => expect(build).toHaveAttribute("aria-invalid", "true"));
    expect(build).toHaveAccessibleDescription(/This value is not accepted by the egg's rules\./);
    expect(screen.getByLabelText("Max players")).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByLabelText("Server jar file")).not.toHaveAttribute("aria-invalid", "true");
    expect(screen.getByRole("group", { name: "Variables" })).toHaveAccessibleDescription(
      "A required variable is empty. Fill in every required variable.",
    );
    expect(screen.getByLabelText("Container port")).toHaveAccessibleDescription(
      /The port the game listens on .* Enter a whole number from 1,024 to 65,535\.$/,
    );
    // DOM order: the egg select comes first and takes focus.
    await waitFor(() => expect(screen.getByLabelText("Egg")).toHaveFocus());
  });

  // AC: SPEC-0001 AC-46
  it("maps 422 errors[].pointer of the fixed fields and keeps the idempotency rules", async () => {
    signIn();
    serveNodes();
    serveEggs([testEgg]);
    const keys: (string | null)[] = [];
    server.use(
      onPost("/api/application/servers", ({ request }) => {
        keys.push(request.headers.get("Idempotency-Key"));
        return problem("validation_failed", {
          errors: [
            { pointer: "/limits/memory_mib", code: "validation_failed" },
            { pointer: "/name", code: "validation_failed" },
            { pointer: "/limits/cpu_percent", code: "validation_failed" },
          ],
        });
      }),
    );
    const { user } = renderApp("/admin/servers/new");
    await fill(user, "Lobby");
    await screen.findByLabelText("Container port");
    await user.click(screen.getByRole("button", { name: "Create server" }));

    await waitFor(() =>
      expect(screen.getByLabelText("Name")).toHaveAccessibleDescription(
        "Enter a name with 1 to 64 characters.",
      ),
    );
    await waitFor(() => expect(screen.getByLabelText("Name")).toHaveFocus());
    expect(screen.getByLabelText("RAM (container, MiB)")).toHaveAccessibleDescription(
      "Enter a whole number from 128 to 1,048,576.",
    );
    expect(screen.getByLabelText("CPU (%)")).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByLabelText("Disk (MiB)")).not.toHaveAttribute("aria-invalid", "true");

    // Same body again → same key; a corrected body → a new key (no idempotency_key_reused).
    await user.click(screen.getByRole("button", { name: "Create server" }));
    await user.clear(screen.getByLabelText("Name"));
    await user.type(screen.getByLabelText("Name"), "Lobby 2");
    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() => expect(keys).toHaveLength(3));
    expect(keys[1]).toBe(keys[0]);
    expect(keys[2]).not.toBe(keys[0]);
  });

  // Task: TASK-0745 AC-02
  it("says at the memory field that the node is too old for more than 64 GiB", async () => {
    signIn();
    serveNodes();
    serveEggs([testEgg]);
    server.use(onPost("/api/application/servers", () => problem("feature_unavailable")));
    const { user } = renderApp("/admin/servers/new");
    await fill(user, "Lobby");
    await screen.findByLabelText("Container port");
    const ram = screen.getByLabelText("RAM (container, MiB)");
    await user.clear(ram);
    await user.type(ram, "65537");
    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() =>
      expect(ram).toHaveAccessibleDescription(
        "The daemon of this node is too old for more than 64 GiB of memory. Update the node, select another one, or enter less memory.",
      ),
    );
    await waitFor(() => expect(ram).toHaveFocus());
  });

  // AC: SPEC-0002 AC-37
  it("validates limits and the container port on the client", async () => {
    signIn();
    serveNodes();
    serveEggs([testEgg]);
    const { user } = renderApp("/admin/servers/new");
    await fill(user, "Lobby");
    const port = await screen.findByLabelText("Container port");
    await user.clear(port);
    await user.type(port, "80");
    await user.clear(screen.getByLabelText("CPU (%)"));
    await user.type(screen.getByLabelText("CPU (%)"), "5");
    await user.click(screen.getByRole("button", { name: "Create server" }));

    expect(screen.getByLabelText("CPU (%)")).toHaveAccessibleDescription(
      "Enter a whole number from 10 to 6,400.",
    );
    expect(port).toHaveAccessibleDescription(/Enter a whole number from 1,024 to 65,535\./);
    await waitFor(() => expect(port).toHaveFocus());
  });

  it.each([
    ["node_full", "This node has no free server slots. Select another node."],
    ["not_found", "The selected node or egg no longer exists."],
  ] as const)("shows %s on the node field", async (code, text) => {
    signIn();
    serveNodes();
    serveEggs([testEgg]);
    server.use(onPost("/api/application/servers", () => problem(code)));
    const { user } = renderApp("/admin/servers/new");
    await fill(user, "Lobby");
    await screen.findByLabelText("Container port");
    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() => expect(screen.getByLabelText("Node")).toHaveAccessibleDescription(text));
  });

  it("shows a 403 from the panel as a form error", async () => {
    signIn();
    serveNodes();
    serveEggs([testEgg]);
    server.use(onPost("/api/application/servers", () => problem("forbidden")));
    const { user } = renderApp("/admin/servers/new");
    await fill(user, "Lobby");
    await screen.findByLabelText("Container port");
    await user.click(screen.getByRole("button", { name: "Create server" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "You do not have permission to do this.",
    );
  });

  // AC: SPEC-0002 AC-37
  it("explains an empty egg list", async () => {
    signIn();
    serveNodes();
    serveEggs([]);
    renderApp("/admin/servers/new");
    expect(await screen.findByText(/There are no eggs yet\./)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Import an egg" })).toHaveAttribute(
      "href",
      "/admin/eggs/import",
    );
  });

  it("says feature_unavailable as not available yet", async () => {
    signIn();
    serveNodes();
    server.use(onGet("/api/application/eggs", () => problem("feature_unavailable")));
    renderApp("/admin/servers/new");
    expect(await screen.findByText("This is not available yet.")).toBeInTheDocument();
  });

  it("does not offer the form to a normal user", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false }));
    renderApp("/admin/servers/new");
    expect(
      await screen.findByText("You do not have permission to create servers."),
    ).toBeInTheDocument();
    expect(screen.queryByLabelText("Name")).not.toBeInTheDocument();
  });
});
