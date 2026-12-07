// Audit J-08 (TASK-0217): the admin create form sets up a Velocity network
// from the default eggs without manual file edits. The proxy gets a generated
// forwarding secret; a Paper backend copies it from a proxy on the same node
// and turns "behind Velocity" on and online mode off; a proxy picking a backend
// that is already set up adopts its secret. Secrets never enter the query cache.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { AdminServer, EggDefinition, EggRecord, Schemas } from "@/lib/api";
import {
  makeAdminServer,
  makeEggRecord,
  makeResourceNode,
  makeResourceServer,
  makeServer,
} from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { serveEggs } from "@/test/eggs";
import { server } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const NODE_ID = "node_01jd0000000000000000000001";
const PROXY_ID = "srv_01jd0000000000000000000011";
const BACKEND_ID = "srv_01jd0000000000000000000012";
const PLAIN_ID = "srv_01jd0000000000000000000013";
const PROXY_SECRET = "Pr0xySecret_from-the-proxy-1234";
const BACKEND_SECRET = "Backend-secret_already-set-5678";
const SECRET = /^[A-Za-z0-9_-]{32}$/;

/** The embedded default egg, exactly as an admin imports it. */
function defaultEgg(name: "paper" | "velocity", id: string): EggRecord {
  const file = join(
    import.meta.dirname,
    "../../../../../internal/panel/eggs/defaults",
    `${name}.json`,
  );
  const definition = JSON.parse(readFileSync(file, "utf8")) as EggDefinition;
  return makeEggRecord({ id, definition, source: null });
}

const VELOCITY = defaultEgg("velocity", "egg_01jd0000000000000000000005");
const PAPER = defaultEgg("paper", "egg_01jd0000000000000000000006");

function adminServer(id: string, variables: AdminServer["variables"]): AdminServer {
  return makeAdminServer({ server: makeServer({ id }), variables });
}

/** Three servers on the node; each answers its admin read with `variables`. */
function serveNetwork(admin: Record<string, AdminServer["variables"] | "fail"> = {}) {
  serveAdminServers([
    makeResourceServer({ id: PROXY_ID, name: "Proxy", bridge_address: `srv-proxy:25577` }),
    makeResourceServer({ id: BACKEND_ID, name: "Lobby", bridge_address: "srv-lobby:25565" }),
    makeResourceServer({ id: PLAIN_ID, name: "Plain", bridge_address: "srv-plain:25565" }),
  ]);
  const variables: Record<string, AdminServer["variables"] | "fail"> = {
    [PROXY_ID]: [
      {
        env_name: "VELOCITY_FORWARDING_SECRET",
        name: "Forwarding secret",
        value: PROXY_SECRET,
        user_access: "hidden",
      },
    ],
    [BACKEND_ID]: [
      {
        env_name: "VELOCITY_SECRET",
        name: "Velocity forwarding secret",
        value: BACKEND_SECRET,
        user_access: "hidden",
      },
    ],
    [PLAIN_ID]: [
      { env_name: "SERVER_JARFILE", name: "Jar", value: "server.jar", user_access: "read" },
    ],
    ...admin,
  };
  server.use(
    onGet("/api/application/nodes", () => json({ data: [makeResourceNode()], next_cursor: null })),
    onGet("/api/application/nodes/{node_id}", () => json(makeResourceNode())),
    onGet("/api/application/nodes/{node_id}/allocations", () =>
      json({ data: [], next_cursor: null }),
    ),
    onGet("/api/application/servers/{server_id}", ({ params }) => {
      const found = variables[params.server_id];
      if (found === undefined) return problem("not_found");
      if (found === "fail") return problem("internal");
      return json(adminServer(params.server_id, found));
    }),
  );
  serveEggs([PAPER, VELOCITY]);
}

function captureCreate() {
  const bodies: Schemas["ServerCreateRequest"][] = [];
  server.use(
    onPost("/api/application/servers", async ({ request }) => {
      bodies.push(await request.json());
      return json(makeServer({ id: "srv_01jd0000000000000000000042" }), 201);
    }),
    onGet("/api/client/servers/{server_id}", ({ params }) =>
      params.server_id === "srv_01jd0000000000000000000042"
        ? json(makeServer({ id: params.server_id }))
        : undefined,
    ),
    onPost("/api/client/servers/{server_id}/console-token", () => problem("node_offline")),
  );
  return bodies;
}

async function start(user: ReturnType<typeof renderApp>["user"], egg: "Paper" | "Velocity") {
  await user.type(await screen.findByLabelText("Name"), "Network");
  await user.selectOptions(screen.getByLabelText("Node"), "node-1");
  await user.selectOptions(screen.getByLabelText("Egg"), egg);
  await screen.findByLabelText(
    egg === "Paper" ? "Velocity forwarding secret" : "Forwarding secret",
  );
}

function value(bodies: Schemas["ServerCreateRequest"][], env: string): string | undefined {
  return bodies[0]?.variables?.find((variable) => variable.env_name === env)?.value;
}

async function optionsOf(picker: HTMLElement): Promise<void> {
  await waitFor(() => expect(within(picker).getAllByRole("option").length).toBeGreaterThan(1));
}

describe("Velocity network preset in /admin/servers/new (audit J-08)", () => {
  it("gives a new Velocity proxy a generated forwarding secret and modern forwarding", async () => {
    signIn();
    serveNetwork();
    const bodies = captureCreate();
    const { user, queryClient } = renderApp("/admin/servers/new");
    await start(user, "Velocity");
    const secret = screen.getByLabelText("Forwarding secret");
    const generated = (secret as HTMLInputElement).value;
    expect(generated).toMatch(SECRET);
    expect(screen.getByLabelText("Forwarding mode")).toHaveValue("modern");

    await user.click(screen.getByRole("button", { name: "Generate a secret" }));
    const regenerated = (secret as HTMLInputElement).value;
    expect(regenerated).toMatch(SECRET);
    expect(regenerated).not.toBe(generated);

    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(value(bodies, "VELOCITY_FORWARDING_SECRET")).toBe(regenerated);
    expect(value(bodies, "FORWARDING_MODE")).toBe("modern");
    expect(serializedQueryCache(queryClient)).not.toContain(regenerated);
  });

  it("adopts the secret of a backend that is already behind Velocity", async () => {
    signIn();
    serveNetwork();
    const bodies = captureCreate();
    const { user, queryClient } = renderApp("/admin/servers/new");
    await start(user, "Velocity");
    const picker = screen.getByLabelText("Fill from a server on this node");
    await optionsOf(picker);
    await user.selectOptions(picker, "Lobby");
    await waitFor(() =>
      expect(screen.getByLabelText("Forwarding secret")).toHaveValue(BACKEND_SECRET),
    );
    expect(screen.getByLabelText("Backend address")).toHaveValue("srv-lobby:25565");
    expect(
      screen.getByText(
        "The forwarding secret was copied from Lobby, which is already set up behind Velocity.",
      ),
    ).toBeInTheDocument();
    // The picker keeps the keyboard focus.
    expect(picker).toHaveFocus();

    // A backend without a secret fills only the address.
    await user.selectOptions(picker, "Plain");
    await waitFor(() =>
      expect(screen.getByLabelText("Backend address")).toHaveValue("srv-plain:25565"),
    );
    expect(screen.getByLabelText("Forwarding secret")).toHaveValue(BACKEND_SECRET);

    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(value(bodies, "VELOCITY_FORWARDING_SECRET")).toBe(BACKEND_SECRET);
    expect(value(bodies, "BACKEND_ADDRESS")).toBe("srv-plain:25565");
    expect(serializedQueryCache(queryClient)).not.toContain(BACKEND_SECRET);
  });

  it("puts a Paper backend behind a picked proxy: secret, Velocity on, online mode off", async () => {
    signIn();
    serveNetwork();
    const bodies = captureCreate();
    const { user, queryClient } = renderApp("/admin/servers/new");
    await start(user, "Paper");
    expect(screen.getByRole("switch", { name: "Behind a Velocity proxy" })).not.toBeChecked();
    expect(screen.getByRole("switch", { name: "Online mode" })).toBeChecked();
    expect(screen.getByLabelText("Velocity forwarding secret")).toHaveValue("");

    const picker = screen.getByLabelText("Use the secret of a Velocity proxy on this node");
    await optionsOf(picker);
    await user.selectOptions(picker, "Proxy");
    await waitFor(() =>
      expect(screen.getByLabelText("Velocity forwarding secret")).toHaveValue(PROXY_SECRET),
    );
    expect(screen.getByRole("switch", { name: "Behind a Velocity proxy" })).toBeChecked();
    expect(screen.getByRole("switch", { name: "Online mode" })).not.toBeChecked();
    expect(
      screen.getByText(
        "Secret copied from Proxy. Behind a Velocity proxy is on and online mode is off.",
      ),
    ).toBeInTheDocument();
    expect(picker).toHaveFocus();

    await user.click(screen.getByRole("switch", { name: "Accept the Minecraft EULA" }));
    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(value(bodies, "VELOCITY_SECRET")).toBe(PROXY_SECRET);
    expect(value(bodies, "VELOCITY_ENABLED")).toBe("true");
    expect(value(bodies, "ONLINE_MODE")).toBe("false");
    expect(serializedQueryCache(queryClient)).not.toContain(PROXY_SECRET);
  });

  it("changes nothing when the picked server has no usable forwarding secret", async () => {
    signIn();
    serveNetwork({
      [PROXY_ID]: [
        {
          env_name: "VELOCITY_FORWARDING_SECRET",
          name: "Forwarding secret",
          value: "",
          user_access: "hidden",
        },
      ],
      [BACKEND_ID]: "fail",
    });
    const { user } = renderApp("/admin/servers/new");
    await start(user, "Paper");
    const picker = screen.getByLabelText("Use the secret of a Velocity proxy on this node");
    await optionsOf(picker);

    await user.selectOptions(picker, "Plain");
    expect(
      await screen.findByText(
        "This server is not a Velocity proxy of the default egg; it has no forwarding secret variable.",
      ),
    ).toBeInTheDocument();

    await user.selectOptions(picker, "Proxy");
    expect(
      await screen.findByText(/This proxy has no forwarding secret in Halvo yet\./),
    ).toBeInTheDocument();

    await user.selectOptions(picker, "Lobby");
    expect(await screen.findByRole("alert")).toHaveTextContent(/./);

    expect(screen.getByLabelText("Velocity forwarding secret")).toHaveValue("");
    expect(screen.getByRole("switch", { name: "Behind a Velocity proxy" })).not.toBeChecked();
    expect(screen.getByRole("switch", { name: "Online mode" })).toBeChecked();
  });

  it("explains the empty node and lets the admin generate a backend secret", async () => {
    signIn();
    serveAdminServers([]);
    server.use(
      onGet("/api/application/nodes", () =>
        json({ data: [makeResourceNode()], next_cursor: null }),
      ),
      onGet("/api/application/nodes/{node_id}", () => json(makeResourceNode({ id: NODE_ID }))),
      onGet("/api/application/nodes/{node_id}/allocations", () =>
        json({ data: [], next_cursor: null }),
      ),
    );
    serveEggs([PAPER, VELOCITY]);
    const { user } = renderApp("/admin/servers/new");
    await start(user, "Paper");
    const picker = screen.getByLabelText("Use the secret of a Velocity proxy on this node");
    await waitFor(() => expect(picker).toBeDisabled());
    expect(
      screen.getByText(
        /There are no other servers on this node yet\. Create the Velocity proxy first/,
      ),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Generate a secret" }));
    expect((screen.getByLabelText("Velocity forwarding secret") as HTMLInputElement).value).toMatch(
      SECRET,
    );
  });
});
