// SPEC-0005 AC-33 (admin server list and pages; AC-32 node ports moved to
// features/allocations/node-allocations-page.test.tsx),
// AC-35 W (delete dialog), TASK-0045 AC-6 (pointers and 409 messages).
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { AdminServer, Node, Schemas } from "@/lib/api";
import {
  makeAdminServer,
  makeAllocation,
  makeDirectoryUser,
  makeEggRecord,
  makeEggSummary,
  makePaperDefinition,
  makeResourceNode,
  makeServer,
  makeServerAllocation,
  makeUser,
  PAPER_EGG_ID,
} from "@/mocks/fixtures";
import { json, onDelete, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { clientServerFor } from "@/mocks/merged-server-page";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { serveEggs } from "@/test/eggs";
import { server as network } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const SERVER_ID = "srv_01jd0000000000000000000001";

function admin(
  overrides: Partial<AdminServer> = {},
  server: Parameters<typeof makeServer>[0] = {},
) {
  const base = makeAdminServer();
  return makeAdminServer({
    server: { ...base.server, generation: 7, runtime_state: "offline", ...server },
    external_id: "whmcs-1",
    allocations: [makeServerAllocation()],
    allocation_limit: 2,
    force_outgoing_ip: false,
    custom_image: null,
    deletion: null,
    generation: 7,
    ...overrides,
  });
}

function serveAdmin(value: AdminServer) {
  network.use(
    onGet("/api/application/servers/{server_id}", () => json(value)),
    // TASK-0435: the merged server page reads the server through the client API too.
    clientServerFor(value),
    onGet("/api/application/nodes/{node_id}/allocations", () =>
      json({
        data: [makeAllocation({ id: "alloc_01jd0000000000000000000005", port: 25570 })],
        next_cursor: null,
      }),
    ),
  );
  serveEggs([makeEggRecord()]);
}

describe("/admin/servers (D22, AC-33)", () => {
  // AC: SPEC-0005 AC-33
  it("lists every server and searches", async () => {
    signIn();
    serveAdminServers([
      makeServer(),
      makeServer({ id: "srv_01jd0000000000000000000002", name: "Survival", suspended: true }),
    ]);
    const { user } = renderApp("/admin/servers");
    expect(await screen.findByRole("link", { name: "Lobby" })).toBeInTheDocument();
    // The state filter offers "Suspended" too; the badge is the row's.
    expect(screen.getByText("Suspended", { ignore: "script, style, option" })).toBeInTheDocument();
    await user.type(screen.getByLabelText("Search servers"), "surv");
    await user.click(screen.getByRole("button", { name: "Search" }));
    await waitFor(() => expect(screen.queryByRole("link", { name: "Lobby" })).toBeNull());
    expect(screen.getByRole("link", { name: "Survival" })).toBeInTheDocument();
    await user.clear(screen.getByLabelText("Search servers"));
    await user.type(screen.getByLabelText("Search servers"), "nothing");
    await user.click(screen.getByRole("button", { name: "Search" }));
    expect(await screen.findByText("No server matches “nothing”.")).toBeInTheDocument();
  });

  // AC: SPEC-0005 AC-33
  it("says so without admin.servers.read", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false }));
    renderApp("/admin/servers");
    expect(
      await screen.findByText("You do not have permission to see all servers."),
    ).toBeInTheDocument();
  });
});

describe("/admin/servers/$serverId details (D24)", () => {
  // AC: SPEC-0005 AC-33
  it("maps the external ID conflict and picks an owner from the directory", async () => {
    signIn();
    serveAdmin(admin());
    const bodies: Schemas["ServerDetailsUpdate"][] = [];
    network.use(
      onGet("/api/application/users", () =>
        json({ data: [makeDirectoryUser({ setup_pending: true })], next_cursor: null }),
      ),
      onPatch("/api/application/servers/{server_id}/details", async ({ request }) => {
        bodies.push(await request.json());
        return bodies.length === 1
          ? problem("conflict", { errors: [{ pointer: "/external_id", code: "conflict" }] })
          : json({
              id: SERVER_ID,
              name: "Lobby",
              description: "",
              external_id: "whmcs-2",
              owner_id: "usr_01jd0000000000000000000002",
            });
      }),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/settings`);
    const details = await screen.findByRole("region", { name: "Owner and external ID" });
    const external = within(details).getByLabelText("External ID");
    await user.clear(external);
    await user.type(external, "whmcs-2");
    await user.click(within(details).getByRole("button", { name: "Save details" }));
    await waitFor(() => expect(external).toHaveAttribute("aria-invalid", "true"));
    expect(external).toHaveAccessibleDescription(/Another server already uses this external ID\./);
    expect(external).toHaveFocus();

    await user.type(within(details).getByLabelText("Find a user by name or email"), "pl");
    const pick = await within(details).findByRole("button", {
      name: "player <player@example.com>",
    });
    expect(within(details).getByText("no password yet")).toBeInTheDocument();
    await user.click(pick);
    expect(details).toHaveTextContent(
      "New owner: player <player@example.com>. Saving ends every open session",
    );
    await user.click(within(details).getByRole("button", { name: "Save details" }));
    await waitFor(() => expect(bodies).toHaveLength(2));
    expect(bodies[1]).toEqual({
      external_id: "whmcs-2",
      owner_id: "usr_01jd0000000000000000000002",
    });
  });
});

describe("/admin/servers/$serverId allocations (D9, D10)", () => {
  // Task: TASK-0640. The last report of a silent node is not what is true now.
  it.each([
    { online: true, says: "In use by the running server", never: "Use unknown" },
    { online: false, says: "Use unknown", never: "In use by the running server" },
  ])("says how a port is used with the node online: $online", async ({ online, says, never }) => {
    signIn();
    serveAdmin(
      admin({ allocations: [makeServerAllocation({ running: true })] }, { node_online: online }),
    );
    renderApp(`/servers/${SERVER_ID}/network`);
    const section = await screen.findByRole("region", { name: "Allocations" });
    expect(await within(section).findByText(says)).toBeInTheDocument();
    expect(within(section).queryByText(never)).toBeNull();
  });

  // A screen reader lists the regions by name, so the server's own ports and
  // the admin's section need different ones.
  // Task: TASK-0741 AC-02
  it.each([
    ["en", "Ports", "Allocations"],
    ["de", "Ports", "Port-Zuweisung"],
  ] as const)(
    "names the two regions of the tab differently in %s",
    async (locale, own, section) => {
      signIn();
      serveAdmin(admin());
      network.use(
        onGet("/api/client/servers/{server_id}/allocations", () =>
          json({ data: [makeServerAllocation()] }),
        ),
      );
      renderApp(`/servers/${SERVER_ID}/network`, { locale });
      const assigned = await screen.findByRole("region", { name: section });
      expect(within(assigned).getByRole("heading", { level: 2, name: section })).toBeVisible();
      const ports = await screen.findByRole("region", { name: own });
      expect(within(ports).getByRole("heading", { level: 2, name: own })).toBeVisible();
    },
  );

  // AC: SPEC-0005 AC-33
  it("adds, chooses the primary, refuses force outgoing IP on a wildcard and sends one request", async () => {
    signIn();
    serveAdmin(admin({ allocations: [makeServerAllocation({ ip: "0.0.0.0" })] }));
    const bodies: Schemas["ServerAllocationsUpdate"][] = [];
    network.use(
      onPatch("/api/application/servers/{server_id}/allocations", async ({ request }) => {
        bodies.push(await request.json());
        return json({
          generation: 8,
          allocations: [],
          allocation_limit: 3,
          force_outgoing_ip: false,
        });
      }),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/network`);
    const section = await screen.findByRole("region", { name: "Allocations" });
    await user.click(
      await within(section).findByRole("checkbox", { name: /203\.0\.113\.5:25570/ }),
    );
    await user.click(within(section).getByLabelText("Force the outgoing IP"));
    await user.click(within(section).getByRole("button", { name: "Save allocations" }));
    expect(within(section).getByLabelText("Force the outgoing IP")).toHaveAccessibleDescription(
      /needs a primary allocation on a concrete address/,
    );
    expect(bodies).toHaveLength(0);
    await user.click(within(section).getByLabelText("Force the outgoing IP"));
    const limit = within(section).getByLabelText("Allocation limit for the owner");
    await user.clear(limit);
    await user.type(limit, "3");
    await user.click(within(section).getByRole("button", { name: "Save allocations" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({
      expected_generation: 7,
      add_ids: ["alloc_01jd0000000000000000000005"],
      remove_ids: [],
      allocation_limit: 3,
      force_outgoing_ip: false,
    });
  });

  it.each([
    [
      "allocation_in_use",
      "The allocation is assigned to a server or still bound by a running container.",
    ],
    ["conflict", "The server was changed in the meantime. Reload the page and try again."],
  ] as const)("shows %s", async (code, text) => {
    signIn();
    serveAdmin(admin());
    network.use(onPatch("/api/application/servers/{server_id}/allocations", () => problem(code)));
    const { user } = renderApp(`/servers/${SERVER_ID}/network`);
    const section = await screen.findByRole("region", { name: "Allocations" });
    await user.click(within(section).getByRole("button", { name: "Save allocations" }));
    expect(await within(section).findByRole("alert")).toHaveTextContent(text);
  });
});

describe("the forced outgoing IP on a rootless node", () => {
  const REASON = "Not available on this node, because its Docker runs without root rights.";

  async function open(value: AdminServer, node: Partial<Node>, options?: { locale: "de" }) {
    signIn();
    serveAdmin(value);
    const bodies: Schemas["ServerAllocationsUpdate"][] = [];
    network.use(
      onGet("/api/application/nodes/{node_id}", () => json(makeResourceNode(node))),
      onPatch("/api/application/servers/{server_id}/allocations", async ({ request }) => {
        bodies.push(await request.json());
        return problem("validation_failed", {
          errors: [{ pointer: "/force_outgoing_ip", code: "validation_failed" }],
        });
      }),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/network`, options);
    const force = await screen.findByLabelText(
      options === undefined ? "Force the outgoing IP" : "Ausgehende IP erzwingen",
    );
    return { user, force, bodies };
  }

  // Task: TASK-0731 AC-02
  it("says why before saving", async () => {
    const { force } = await open(admin(), { docker_mode: "rootless" });
    await waitFor(() => expect(force).toBeDisabled());
    expect(force).toHaveAccessibleDescription(REASON);
  });

  // Task: TASK-0731 AC-02
  it("says it in German", async () => {
    const { force } = await open(admin(), { docker_mode: "rootless" }, { locale: "de" });
    await waitFor(() => expect(force).toBeDisabled());
    expect(force).toHaveAccessibleDescription(
      "Auf diesem Knoten nicht verfügbar, weil sein Docker ohne Root-Rechte läuft.",
    );
  });

  // Task: TASK-0731 AC-02
  it("lets a server that has it keep it or switch it off", async () => {
    const { user, force, bodies } = await open(admin({ force_outgoing_ip: true }), {
      docker_mode: "rootless",
    });
    await waitFor(() =>
      expect(force).toHaveAccessibleDescription(
        `${REASON} The server does not start until this is off.`,
      ),
    );
    expect(force).toBeChecked();
    await user.click(force);
    expect(force).not.toBeChecked();
    // A click by mistake can be taken back.
    expect(force).toBeEnabled();
    await user.click(screen.getByRole("button", { name: "Save allocations" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.force_outgoing_ip).toBe(false);
  });

  // Who may not see the node learns it from the refusal.
  // Task: TASK-0731 AC-02
  it.each([null, "root"] as const)("leaves the choice open when the mode is %s", async (mode) => {
    const { user, force, bodies } = await open(admin(), { docker_mode: mode });
    expect(force).toBeEnabled();
    await user.click(force);
    await user.click(screen.getByRole("button", { name: "Save allocations" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.force_outgoing_ip).toBe(true);
    await waitFor(() =>
      expect(force).toHaveAccessibleDescription(/and a node whose Docker runs as root\.$/),
    );
  });
});

describe("/admin/servers/$serverId allocations: pages and pointers (D9)", () => {
  // AC: SPEC-0005 AC-33
  it("offers free allocations beyond the first page", async () => {
    signIn();
    serveAdmin(admin());
    const cursors: (string | null)[] = [];
    const bodies: Schemas["ServerAllocationsUpdate"][] = [];
    network.use(
      onGet("/api/application/nodes/{node_id}/allocations", ({ request }) => {
        const cursor = new URL(request.url).searchParams.get("cursor");
        cursors.push(cursor);
        return cursor === null
          ? json({
              data: [makeAllocation({ id: "alloc_01jd0000000000000000000005", port: 25570 })],
              next_cursor: "page-2",
            })
          : json({
              data: [makeAllocation({ id: "alloc_01jd0000000000000000000006", port: 25571 })],
              next_cursor: null,
            });
      }),
      onPatch("/api/application/servers/{server_id}/allocations", async ({ request }) => {
        bodies.push(await request.json());
        return json({
          generation: 8,
          allocations: [],
          allocation_limit: 2,
          force_outgoing_ip: false,
        });
      }),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/network`);
    const section = await screen.findByRole("region", { name: "Allocations" });
    await within(section).findByRole("checkbox", { name: /:25570/ });
    expect(within(section).queryByRole("checkbox", { name: /:25571/ })).toBeNull();
    await user.click(within(section).getByRole("button", { name: "Load more free allocations" }));
    await user.click(await within(section).findByRole("checkbox", { name: /:25571/ }));
    expect(cursors).toEqual([null, "page-2"]);
    expect(
      within(section).queryByRole("button", { name: "Load more free allocations" }),
    ).toBeNull();
    await user.click(within(section).getByRole("button", { name: "Save allocations" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.add_ids).toEqual(["alloc_01jd0000000000000000000006"]);
  });

  // AC: SPEC-0005 AC-33
  it("shows, links and focuses a 422 at /primary_id", async () => {
    signIn();
    serveAdmin(admin());
    network.use(
      onPatch("/api/application/servers/{server_id}/allocations", () =>
        problem("validation_failed", {
          errors: [{ pointer: "/primary_id", code: "validation_failed" }],
        }),
      ),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/network`);
    const section = await screen.findByRole("region", { name: "Allocations" });
    await user.click(within(section).getByRole("button", { name: "Save allocations" }));
    const assigned = within(section).getByRole("group", { name: "Assigned allocations" });
    await waitFor(() =>
      expect(assigned).toHaveAccessibleDescription(
        "Choose one of the server's allocations as the primary.",
      ),
    );
    expect(assigned).toHaveFocus();
    expect(within(section).queryByRole("alert")).toBeNull();
  });

  // AC: SPEC-0005 AC-33
  it("shows, links and focuses a 422 at /add_ids (more than 100 allocations)", async () => {
    signIn();
    serveAdmin(admin());
    network.use(
      onPatch("/api/application/servers/{server_id}/allocations", () =>
        problem("validation_failed", {
          errors: [{ pointer: "/add_ids", code: "validation_failed" }],
        }),
      ),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/network`);
    const section = await screen.findByRole("region", { name: "Allocations" });
    await user.click(await within(section).findByRole("checkbox", { name: /:25570/ }));
    await user.click(within(section).getByRole("button", { name: "Save allocations" }));
    const add = within(section).getByRole("group", { name: "Add free allocations of the node" });
    await waitFor(() =>
      expect(add).toHaveAccessibleDescription("A server can have at most 100 allocations."),
    );
    expect(add).toHaveFocus();
    expect(within(section).queryByRole("alert")).toBeNull();
  });
});

describe("/admin/servers/$serverId startup (D26)", () => {
  // AC: SPEC-0005 AC-33
  it("locks the egg while running and warns about custom images", async () => {
    signIn();
    serveAdmin(admin({}, { runtime_state: "running", egg_id: PAPER_EGG_ID }));
    serveEggs([makeEggRecord({ id: PAPER_EGG_ID })]);
    const bodies: Schemas["AdminStartupUpdate"][] = [];
    network.use(
      onPatch("/api/application/servers/{server_id}/startup", async ({ request }) => {
        bodies.push(await request.json());
        return json({
          generation: 8,
          egg_id: PAPER_EGG_ID,
          image_label: null,
          custom_image: "ghcr.io/example/paper:1",
          startup_label: "Default",
          reinstall_command_id: null,
        });
      }),
    );
    const { user, queryClient } = renderApp(`/servers/${SERVER_ID}/startup`);
    const section = await screen.findByRole("region", { name: "Image and command" });
    const egg = await within(section).findByLabelText("Egg");
    expect(egg).toBeDisabled();
    expect(egg).toHaveAccessibleDescription(/only while the server is offline/);
    await user.click(within(section).getByLabelText("A custom image"));
    const reference = within(section).getByLabelText("Image reference");
    expect(reference).toHaveAccessibleDescription(/trusted image list/);
    await user.type(reference, "ghcr.io/example/paper:1");
    await user.click(screen.getByRole("button", { name: "Save startup settings" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toMatchObject({
      expected_generation: 7,
      custom_image: "ghcr.io/example/paper:1",
    });
    expect(
      await screen.findByText("Startup saved. Restart the server to apply it."),
    ).toBeInTheDocument();
    // S-13: hidden values never enter the shared cache.
    expect(serializedQueryCache(queryClient)).not.toContain("EXAMPLE-hidden-value");
  });

  // AC: SPEC-0005 AC-33
  it("lists eggs beyond the first page and always offers the current egg", async () => {
    const CURRENT = "egg_01jd0000000000000000000009";
    const SECOND = "egg_01jd0000000000000000000008";
    signIn();
    serveAdmin(admin({}, { egg_id: CURRENT }));
    const cursors: (string | null)[] = [];
    network.use(
      onGet("/api/application/eggs", ({ request }) => {
        const cursor = new URL(request.url).searchParams.get("cursor");
        cursors.push(cursor);
        return json(
          cursor === null
            ? { data: [makeEggSummary({ id: PAPER_EGG_ID, name: "Paper" })], next_cursor: "p2" }
            : { data: [makeEggSummary({ id: SECOND, name: "Vanilla" })], next_cursor: null },
        );
      }),
      // The current egg is in neither page (e.g. the list moved under the cursor).
      onGet("/api/application/eggs/{egg_id}", ({ params }) =>
        json(
          makeEggRecord({
            id: params.egg_id as string,
            definition: makePaperDefinition({
              name: params.egg_id === CURRENT ? "Forge" : "Other",
            }),
          }),
        ),
      ),
    );
    renderApp(`/servers/${SERVER_ID}/startup`);
    const section = await screen.findByRole("region", { name: "Image and command" });
    const egg = await within(section).findByLabelText("Egg");
    await waitFor(() => expect(cursors).toEqual([null, "p2"]));
    await waitFor(() =>
      expect(
        within(egg)
          .getAllByRole("option")
          .map((option) => option.textContent),
      ).toEqual(["Forge", "Paper", "Vanilla"]),
    );
    expect(egg).toHaveValue(CURRENT);
  });

  // AC: SPEC-0005 AC-33
  it("shows server_must_be_offline", async () => {
    signIn();
    serveAdmin(admin({}, { egg_id: PAPER_EGG_ID }));
    serveEggs([makeEggRecord({ id: PAPER_EGG_ID })]);
    network.use(
      onPatch("/api/application/servers/{server_id}/startup", () =>
        problem("server_must_be_offline"),
      ),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    const section = await screen.findByRole("region", { name: "Image and command" });
    // The save bar shows once something changed (TASK-0435 AC-02).
    await user.click(await within(section).findByLabelText(/Reinstall the server after saving/));
    const bar = screen.getByRole("region", { name: "Unsaved changes" });
    await user.click(within(bar).getByRole("button", { name: "Save startup settings" }));
    expect(await within(bar).findByRole("alert")).toHaveTextContent(
      "Stop the server before changing its egg.",
    );
  });
});

describe("/admin/servers/$serverId lifecycle (D28, D30, D32)", () => {
  // AC: SPEC-0005 AC-33
  // AC: SPEC-0005 AC-35
  it("deletes with a dialog that names the server and offers force", async () => {
    signIn();
    serveAdmin(admin());
    const calls: string[] = [];
    network.use(
      onDelete("/api/application/servers/{server_id}", ({ request }) => {
        calls.push(new URL(request.url).search);
        return json({ command_id: "cmd_01jd0000000000000000000011" }, 202);
      }),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/settings`);
    const trigger = await screen.findByRole("button", { name: "Delete server" });
    await user.click(trigger);
    const dialog = await screen.findByRole("alertdialog", { name: "Delete Lobby?" });
    expect(dialog).toHaveTextContent(
      "The server “Lobby” and all its files are deleted on the node.",
    );
    const force = within(dialog).getByLabelText("Force the deletion");
    expect(force).toHaveAccessibleDescription(/Releases the allocations and subusers now/);
    await user.click(force);
    await user.click(within(dialog).getByRole("button", { name: "Force delete server" }));
    await waitFor(() => expect(calls).toEqual(["?force=true&keep_backups=true"]));
  });

  // AC: SPEC-0005 AC-33
  it("shows the deletion state and hides the editors", async () => {
    signIn();
    serveAdmin(
      admin({ deletion: { state: "failed", error_type: "urn:halvo:problem:runtime_failed" } }),
    );
    renderApp(`/servers/${SERVER_ID}/settings`);
    expect(await screen.findAllByText("Deletion failed")).not.toHaveLength(0);
    expect(screen.getByText(/The container runtime on the node failed\./)).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Owner and external ID" })).toBeNull();
    expect(screen.getByRole("button", { name: "Retry the deletion" })).toBeInTheDocument();
  });

  // AC: SPEC-0005 AC-33
  it("suspends after a confirmation and toggles the install state", async () => {
    signIn();
    serveAdmin(admin());
    const sent: unknown[] = [];
    network.use(
      onPost("/api/application/servers/{server_id}/suspension", async ({ request }) => {
        sent.push(await request.json());
        return json({ suspended: true, generation: 8, stop_command_id: null });
      }),
      onPost("/api/application/servers/{server_id}/install-state", async ({ request }) => {
        sent.push(await request.json());
        return problem("server_installing");
      }),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/settings`);
    await user.click(await screen.findByRole("button", { name: "Suspend" }));
    await user.click(
      within(await screen.findByRole("alertdialog", { name: "Suspend Lobby?" })).getByRole(
        "button",
        {
          name: "Suspend server",
        },
      ),
    );
    await waitFor(() => expect(sent).toEqual([{ suspended: true }]));
    await user.click(screen.getByRole("button", { name: "Mark as installed" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Mark Lobby as installed?" });
    await user.click(within(dialog).getByRole("button", { name: "Mark as installed" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "An install is pending or running. Wait until it has finished.",
    );
  });
});
