// SPEC-0011 AC-07 (TASK-0109 AC-1, TASK-0103 forward note): the admin mount
// pages (create with local path checks and the byte bounds, the panel's 409,
// edit with the narrowing warning, delete refused while a server transfers),
// the admin server mount section and the client mounts page (toggle a
// user-mountable mount, admin-set and no-permission states).
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Schemas } from "@/lib/api";
import { makeAdminServer, makeNode, makeServer, makeUser } from "@/mocks/fixtures";
import {
  json,
  onDelete,
  onGet,
  onPatch,
  onPost,
  onPut,
  problem,
  type RequestBody,
} from "@/mocks/http";
import { clientServerFor } from "@/mocks/merged-server-page";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

type Mount = Schemas["Mount"];
type ServerMount = Schemas["ServerMount"];
type CreateBody = RequestBody<"/api/application/mounts", "post">;

const SERVER_ID = "srv_01jd0000000000000000000001";
const MOUNT_ID = "mnt_01jd0000000000000000000001";

function makeMount(overrides: Partial<Mount> = {}): Mount {
  return {
    id: MOUNT_ID,
    name: "Maps",
    description: "",
    source_path: "/srv/halvo/mounts/maps",
    target_path: "/mnt/maps",
    read_only: true,
    user_mountable: true,
    node_ids: [],
    egg_ids: [],
    created_at: "2026-11-25T08:00:00Z",
    ...overrides,
  };
}

function makeServerMount(overrides: Partial<ServerMount> = {}): ServerMount {
  return {
    mount_id: MOUNT_ID,
    name: "Maps",
    description: "Shared maps",
    target_path: "/mnt/maps",
    read_only: true,
    user_mountable: true,
    enabled: false,
    ...overrides,
  };
}

function serveLists() {
  network.use(
    onGet("/api/application/nodes", () =>
      json({
        data: [makeNode(), makeNode({ id: "node_01jd0000000000000000000002", name: "node-2" })],
        next_cursor: null,
      }),
    ),
    onGet("/api/application/eggs", () => json({ data: [], next_cursor: null })),
  );
}

describe("/admin/mounts", () => {
  // AC: SPEC-0011 AC-07
  it("shows the empty state with the mount root hint", async () => {
    signIn();
    network.use(onGet("/api/application/mounts", () => json({ data: [], next_cursor: null })));
    renderApp("/admin/mounts");
    expect(await screen.findByText(/No mount exists yet\./)).toHaveTextContent("/srv/halvo/mounts");
    expect(screen.getByRole("link", { name: "New mount" })).toHaveAttribute(
      "href",
      "/admin/mounts/new",
    );
  });

  // AC: SPEC-0011 AC-07
  it("lists mounts with their paths, mode and restrictions", async () => {
    signIn();
    network.use(
      onGet("/api/application/mounts", () =>
        json({
          data: [
            makeMount(),
            makeMount({
              id: "mnt_01jd0000000000000000000002",
              name: "Plugins",
              read_only: false,
              user_mountable: false,
              node_ids: ["node_01jd0000000000000000000001"],
            }),
          ],
          next_cursor: null,
        }),
      ),
    );
    renderApp("/admin/mounts");
    const list = await screen.findByRole("list", { name: "Mounts" });
    const items = within(list).getAllByRole("listitem");
    expect(items[0]).toHaveTextContent(
      "MapsRead-onlyUsers may switch it on/srv/halvo/mounts/maps → /mnt/mapsAllowed on every node, for every egg",
    );
    expect(items[1]).toHaveTextContent("PluginsWritable");
    expect(items[1]).toHaveTextContent("Allowed on 1 node, for every egg");
  });

  // AC: SPEC-0011 AC-07
  it("checks the paths locally, shows the byte bounds and creates the mount", async () => {
    signIn();
    serveLists();
    const bodies: CreateBody[] = [];
    network.use(
      onPost("/api/application/mounts", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        if (bodies.length === 1)
          return problem("conflict", { errors: [{ pointer: "/name", code: "conflict" }] });
        return json(makeMount({ ...body, id: MOUNT_ID, description: body.description ?? "" }), 201);
      }),
      onGet("/api/application/mounts/{mount_id}", () => json(makeMount())),
      onGet("/api/application/mounts", () => json({ data: [], next_cursor: null })),
    );
    const { user, router } = renderApp("/admin/mounts/new");
    const name = await screen.findByRole("textbox", { name: "Name" });
    const source = screen.getByRole("textbox", { name: "Host directory" });
    const target = screen.getByRole("textbox", { name: "Path in the container" });
    expect(target).toHaveValue("/mnt/");

    await user.type(name, "Karten");
    await user.type(source, "/srv/Größe/");
    await user.click(screen.getByRole("button", { name: "Create mount" }));
    expect(source).toHaveFocus();
    expect(source).toHaveAccessibleDescription(/The path must not end with “\/”\./);
    expect(source).toHaveAccessibleDescription(
      /Longest part: 7 of 255 bytes · whole path: 13 of 4,096 bytes/,
    );
    expect(target).toHaveAccessibleDescription(/The path must not end with “\/”\./);

    await user.clear(source);
    await user.type(source, `/srv/${"é".repeat(128)}`);
    await user.click(screen.getByRole("button", { name: "Create mount" }));
    expect(source).toHaveAccessibleDescription(
      /Each part between two slashes may have at most 255 bytes\./,
    );

    await user.clear(source);
    await user.type(source, "/srv/Größe/Übersicht");
    await user.clear(target);
    await user.type(target, "/home/container/maps");
    await user.click(screen.getByRole("button", { name: "Create mount" }));
    expect(target).toHaveFocus();
    expect(target).toHaveAccessibleDescription(/The container path must be below \/mnt\//);

    await user.clear(target);
    await user.type(target, "/mnt/karten");
    await user.click(screen.getByRole("checkbox", { name: "node-2" }));
    await user.click(screen.getByRole("button", { name: "Create mount" }));
    await waitFor(() =>
      expect(name).toHaveAccessibleDescription("Another mount already has this name."),
    );
    expect(name).toHaveFocus();

    await user.click(screen.getByRole("button", { name: "Create mount" }));
    await waitFor(() => expect(router.state.location.pathname).toBe(`/admin/mounts/${MOUNT_ID}`));
    expect(bodies[1]).toEqual({
      name: "Karten",
      description: "",
      source_path: "/srv/Größe/Übersicht",
      target_path: "/mnt/karten",
      read_only: true,
      user_mountable: false,
      node_ids: ["node_01jd0000000000000000000002"],
      egg_ids: [],
    });
  });

  // AC: SPEC-0011 AC-07
  it("saves only the changed fields and warns before narrowing", async () => {
    signIn();
    serveLists();
    const patches: RequestBody<"/api/application/mounts/{mount_id}", "patch">[] = [];
    let mount = makeMount();
    network.use(
      onGet("/api/application/mounts/{mount_id}", () => json(mount)),
      onPatch("/api/application/mounts/{mount_id}", async ({ request }) => {
        const body = await request.json();
        patches.push(body);
        mount = makeMount({ ...body });
        return json(mount);
      }),
    );
    const { user } = renderApp(`/admin/mounts/${MOUNT_ID}`);
    await screen.findByRole("heading", { level: 1, name: "Maps" });
    await user.click(await screen.findByRole("checkbox", { name: "node-1" }));
    expect(document.querySelector("[data-warning=mount-narrowing]")).toHaveTextContent(
      "Servers this mount no longer fits lose it when you save.",
    );
    const save = screen.getByRole("button", { name: "Save mount" });
    const row = save.closest<HTMLElement>("[data-save-row]");
    expect(row).toHaveTextContent("Unsaved changes");
    await user.click(save);
    // Task: TASK-0640. The answer stands beside the button, not at the top of the page.
    expect(
      await screen.findByText("The mount was saved. Servers apply it at their next start."),
    ).toBeVisible();
    expect(row).toHaveTextContent("The mount was saved.");
    expect(row).not.toHaveTextContent("Unsaved changes");
    expect(patches).toEqual([{ node_ids: ["node_01jd0000000000000000000001"] }]);
  });

  // AC: SPEC-0011 AC-07
  it("explains a deletion refused while a server with the mount transfers (D47(4))", async () => {
    signIn();
    serveLists();
    network.use(
      onGet("/api/application/mounts/{mount_id}", () => json(makeMount())),
      onDelete("/api/application/mounts/{mount_id}", () => problem("server_transferring")),
    );
    const { user } = renderApp(`/admin/mounts/${MOUNT_ID}`);
    await user.click(await screen.findByRole("button", { name: "Delete mount" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Delete the mount Maps?" });
    await user.click(within(dialog).getByRole("button", { name: "Delete mount" }));
    await waitFor(() =>
      expect(within(dialog).getByRole("alert")).toHaveTextContent(
        "A server that uses this mount is being moved to another node. Delete the mount when the transfer has finished.",
      ),
    );
  });

  // AC: SPEC-0011 AC-07
  it("shows no access without the permission", async () => {
    signIn(makeUser({ root_admin: false }));
    network.use(onGet("/api/client/servers", () => json({ data: [], next_cursor: null })));
    renderApp("/admin/mounts");
    expect(await screen.findByText("You do not have permission to see mounts.")).toBeVisible();
  });
});

describe("admin server mounts", () => {
  // AC: SPEC-0011 AC-07
  it("sets the enabled mounts and explains the panel's refusal", async () => {
    signIn();
    const puts: string[][] = [];
    network.use(
      onGet("/api/application/servers/{server_id}", () => json(makeAdminServer())),
      clientServerFor(makeAdminServer()),
      onGet("/api/application/nodes/{node_id}/allocations", () =>
        json({ data: [], next_cursor: null }),
      ),
      onGet("/api/application/eggs", () => json({ data: [], next_cursor: null })),
      onGet("/api/application/eggs/{egg_id}", () => problem("not_found")),
      onGet("/api/application/servers/{server_id}/mounts", () =>
        json({
          data: [
            makeServerMount(),
            makeServerMount({
              mount_id: "mnt_01jd0000000000000000000002",
              name: "Plugins",
              target_path: "/mnt/plugins",
              user_mountable: false,
              read_only: false,
              enabled: true,
            }),
          ],
        }),
      ),
      onPut("/api/application/servers/{server_id}/mounts", async ({ request }) => {
        const { mount_ids } = await request.json();
        puts.push(mount_ids);
        return puts.length === 1
          ? problem("mount_invalid")
          : json({ data: [makeServerMount({ enabled: true })] });
      }),
    );
    // TASK-0435: the admin mounts are on the merged page's mounts tab.
    const { user } = renderApp(`/servers/${SERVER_ID}/mounts`);
    const section = await screen.findByRole("region", { name: "Mounts" });
    const maps = await within(section).findByRole("checkbox", { name: /Maps/ });
    expect(within(section).getByRole("checkbox", { name: /Plugins/ })).toBeChecked();
    expect(section).not.toHaveTextContent("/srv/");
    await user.click(maps);
    await user.click(within(section).getByRole("button", { name: "Save mounts" }));
    await waitFor(() =>
      expect(within(section).getByRole("alert")).toHaveTextContent(
        "same or nested container paths",
      ),
    );
    await user.click(within(section).getByRole("button", { name: "Save mounts" }));
    expect(
      await within(section).findByText("Mounts saved. They apply at the server's next start."),
    ).toBeVisible();
    expect(puts[1]).toEqual(["mnt_01jd0000000000000000000002", MOUNT_ID]);
  });
});

describe("/servers/$serverId/mounts (P-UI-12)", () => {
  function serveClient(permissions: string[], transferring = false) {
    network.use(
      onGet("/api/client/servers/{server_id}", () =>
        json(
          makeServer({
            access: "subuser",
            transferring,
            effective_permissions: permissions as never,
          }),
        ),
      ),
      onGet("/api/client/servers/{server_id}/mounts", () =>
        json({
          data: [
            makeServerMount(),
            makeServerMount({
              mount_id: "mnt_01jd0000000000000000000002",
              name: "Plugins",
              description: "",
              target_path: "/mnt/plugins",
              user_mountable: false,
              enabled: true,
            }),
          ],
        }),
      ),
    );
  }

  // AC: SPEC-0011 AC-07
  it("toggles a user-mountable mount and says when it applies", async () => {
    signIn(
      makeUser({ id: "usr_01jd0000000000000000000002", username: "player", root_admin: false }),
    );
    serveClient(["server.details.read", "server.mounts.update"]);
    const bodies: boolean[] = [];
    network.use(
      onPut("/api/client/servers/{server_id}/mounts/{mount_id}", async ({ request }) => {
        const { enabled } = await request.json();
        bodies.push(enabled);
        return json(makeServerMount({ enabled }));
      }),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/mounts`);
    const maps = await screen.findByRole("checkbox", { name: "Maps Enabled" });
    expect(maps).not.toBeChecked();
    const plugins = screen.getByRole("checkbox", { name: "Plugins Enabled" });
    expect(plugins).toBeChecked();
    expect(plugins).toBeDisabled();
    expect(plugins).toHaveAccessibleDescription("Set by an admin");
    await user.click(maps);
    expect(
      await screen.findByText("Maps is enabled. It is available after the next start."),
    ).toBeVisible();
    expect(screen.getByRole("checkbox", { name: "Maps Enabled" })).toBeChecked();
    expect(bodies).toEqual([true]);
    expect(screen.getByRole("link", { name: "Mounts" })).toHaveAttribute(
      "href",
      `/servers/${SERVER_ID}/mounts`,
    );
  });

  // AC: SPEC-0011 AC-07
  it("shows the toggle disabled without the permission and while the server moves", async () => {
    signIn(
      makeUser({ id: "usr_01jd0000000000000000000002", username: "player", root_admin: false }),
    );
    serveClient(["server.details.read"]);
    const first = renderApp(`/servers/${SERVER_ID}/mounts`);
    const maps = await screen.findByRole("checkbox", { name: "Maps Enabled" });
    expect(maps).toBeDisabled();
    expect(maps).toHaveAccessibleDescription("You may not change mounts");
    first.unmount();

    serveClient(["server.details.read", "server.mounts.update"], true);
    renderApp(`/servers/${SERVER_ID}/mounts`);
    const moving = await screen.findByRole("checkbox", { name: "Maps Enabled" });
    expect(moving).toBeDisabled();
    expect(moving).toHaveAccessibleDescription("Not while the server is moving");
    expect(document.querySelector("[data-banner=transferring]")).toHaveTextContent(
      "This server is being moved to another node",
    );
  });

  // AC: SPEC-0011 AC-07
  it("shows the empty state", async () => {
    signIn();
    network.use(onGet("/api/client/servers/{server_id}", () => json(makeServer())));
    renderApp(`/servers/${SERVER_ID}/mounts`);
    expect(await screen.findByText("No mount is available for this server.")).toBeVisible();
  });
});

describe("a mount that the last start left out", () => {
  const PLUGINS = "mnt_01jd0000000000000000000002";
  const DATA = "mnt_01jd0000000000000000000003";
  const skipped = [
    makeServerMount({ enabled: true, skipped_reason: "mount_invalid" }),
    makeServerMount({
      mount_id: PLUGINS,
      name: "Plugins",
      target_path: "/home/container/plugins",
      enabled: true,
      skipped_reason: "mount_not_allowed",
    }),
    makeServerMount({
      mount_id: DATA,
      name: "Data",
      target_path: "/mnt/data",
      read_only: false,
      enabled: true,
      skipped_reason: "mount_shares_filesystem",
    }),
    makeServerMount({ mount_id: "mnt_01jd0000000000000000000004", name: "Free", enabled: true }),
  ];
  const reasons = {
    en: [
      "The server last started without this mount",
      /Maps.*breaks a rule of the node, or the directory does not exist there/,
      /Plugins.*among the files of the server\. The operator of the node does not allow that/,
      /Data.*on the same filesystem as the server data or backups/,
    ],
    de: [
      "Der Server ist zuletzt ohne diesen Mount gestartet",
      /Maps.*verstößt gegen eine Regel des Knotens, oder das Verzeichnis fehlt dort/,
      /Plugins.*zwischen den Dateien des Servers\. Das erlaubt der Betreiber des Knotens nicht/,
      /Data.*im selben Dateisystem wie die Serverdaten oder Backups/,
    ],
  } as const;

  function serveAdmin(list: () => ServerMount[]) {
    network.use(
      onGet("/api/application/servers/{server_id}", () => json(makeAdminServer())),
      clientServerFor(makeAdminServer()),
      onGet("/api/application/nodes/{node_id}/allocations", () =>
        json({ data: [], next_cursor: null }),
      ),
      onGet("/api/application/eggs", () => json({ data: [], next_cursor: null })),
      onGet("/api/application/eggs/{egg_id}", () => problem("not_found")),
      onGet("/api/application/servers/{server_id}/mounts", () => json({ data: list() })),
    );
  }
  const notes = () => [...document.querySelectorAll("[data-skipped-mount]")];

  // Task: TASK-0677 AC-01
  it.each(["en", "de"] as const)("tells an admin the reason (%s)", async (locale) => {
    signIn();
    serveAdmin(() => skipped);
    renderApp(`/servers/${SERVER_ID}/mounts`, { locale });
    const [title, ...texts] = reasons[locale];
    const maps = await screen.findByRole("checkbox", {
      name: /Maps/,
      description: new RegExp(title),
    });
    expect(maps).toHaveAccessibleName(/^Maps/);
    expect(maps).not.toHaveAccessibleName(new RegExp(title));
    const items = screen.getAllByRole("listitem").filter((item) => item.querySelector("label"));
    for (const [i, text] of texts.entries()) expect(items[i]).toHaveTextContent(text);
    expect(notes()).toHaveLength(3);
    expect(screen.getByRole("checkbox", { name: /Free/ })).not.toHaveAccessibleDescription();
  });

  // Task: TASK-0677 AC-01
  it("shows no note after a start with all mounts", async () => {
    signIn();
    let list = skipped;
    serveAdmin(() => list);
    const first = renderApp(`/servers/${SERVER_ID}/mounts`);
    await screen.findByRole("checkbox", { name: /Maps/ });
    expect(notes()).toHaveLength(3);
    first.unmount();

    list = skipped.map(({ skipped_reason: _, ...mount }) => mount);
    renderApp(`/servers/${SERVER_ID}/mounts`);
    await screen.findByRole("checkbox", { name: /Maps/ });
    expect(notes()).toHaveLength(0);
  });

  // Task: TASK-0677 AC-01, negative case 1
  it("tells a user of the server only that it is missing", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false }));
    network.use(
      onGet("/api/client/servers/{server_id}", () =>
        json(makeServer({ access: "subuser", effective_permissions: ["server.details.read"] })),
      ),
      onGet("/api/client/servers/{server_id}/mounts", () => json({ data: skipped })),
    );
    renderApp(`/servers/${SERVER_ID}/mounts`);
    const maps = await screen.findByRole("checkbox", { name: "Maps Enabled" });
    expect(maps).toHaveAccessibleDescription(
      "You may not change mounts The server last started without this mount Ask an admin if the server needs it.",
    );
    expect(notes()).toHaveLength(3);
    for (const note of notes()) {
      expect(note).toHaveTextContent(
        /^The server last started without this mountAsk an admin if the server needs it\.$/,
      );
    }
  });
});

describe("review fixes (rv0109 F3, F8)", () => {
  const holder = makeUser({ id: "usr_01jd0000000000000000000007", root_admin: false });
  const grant = (permission: string) => ({ permission, scope: { all: true, node_ids: [] } });

  // AC: SPEC-0011 AC-07
  it("offers every page of nodes in the mount editor", async () => {
    signIn();
    const nodes = Array.from({ length: 30 }, (_, i) =>
      makeNode({ id: `node_01jd${String(i + 1).padStart(22, "0")}`, name: `node-${i + 1}` }),
    );
    network.use(
      onGet("/api/application/eggs", () => json({ data: [], next_cursor: null })),
      onGet("/api/application/nodes", ({ request }) =>
        new URL(request.url).searchParams.get("cursor") === null
          ? json({ data: nodes.slice(0, 25), next_cursor: "page-2" })
          : json({ data: nodes.slice(25), next_cursor: null }),
      ),
    );
    renderApp("/admin/mounts/new");
    expect(await screen.findByRole("checkbox", { name: "node-30" })).toBeVisible();
  });

  // AC: SPEC-0011 AC-07
  it("says why the node and egg lists are missing without the read permissions", async () => {
    signIn(holder, [grant("admin.mounts.read"), grant("admin.mounts.manage")]);
    renderApp("/admin/mounts/new");
    expect(
      await screen.findByText("Choosing nodes needs the permission to see nodes."),
    ).toBeVisible();
    expect(screen.getByText("Choosing eggs needs the permission to see eggs.")).toBeVisible();
  });

  // AC: SPEC-0011 AC-07
  it("explains locked admin server mounts without admin.mounts.manage (F8)", async () => {
    signIn(holder, [grant("admin.servers.read")]);
    network.use(
      onGet("/api/application/servers/{server_id}", () => json(makeAdminServer())),
      clientServerFor(makeAdminServer()),
      onGet("/api/application/servers/{server_id}/mounts", () =>
        json({ data: [makeServerMount()] }),
      ),
    );
    // TASK-0435: the admin mounts are on the merged page's mounts tab.
    renderApp(`/servers/${SERVER_ID}/mounts`);
    const section = await screen.findByRole("region", { name: "Mounts" });
    expect(
      await within(section).findByText(
        "Changing a server's mounts needs the permission to manage mounts.",
      ),
    ).toBeVisible();
    expect(within(section).getByRole("checkbox", { name: /Maps/ })).toBeDisabled();
    expect(within(section).queryByRole("button", { name: "Save mounts" })).toBeNull();
  });
});
