// Where the focus goes on the pages of one server (WCAG 2.4.3, r4 findings 7
// to 10 and 18): after a removal to the next row, then to the section; while a
// request runs it stays on its button; after a control goes away it stays in
// the section. Never on the page.
import { screen, waitFor, within } from "@testing-library/react";
import { delay } from "msw";
import { describe, expect, it } from "vitest";
import type { Database } from "@/features/databases/database-model";
import type { ServerMount } from "@/features/mounts/mount-model";
import type { Schedule } from "@/features/schedules/schedule-model";
import type { Backup, ServerAllocation, Subuser } from "@/lib/api";
import { makeBackup } from "@/mocks/backup-fixtures";
import { onDaemonPost } from "@/mocks/daemon-http";
import {
  makeAdminServer,
  makeEntry,
  makeEntryList,
  makeServer,
  makeServerAllocation,
  makeServerStartup,
  makeSubuser,
} from "@/mocks/fixtures";
import { json, onDelete, onGet, onPatch, onPost, onPut, problem } from "@/mocks/http";
import { makeDatabase, makeSchedule } from "@/mocks/schedule-db-fixtures";
import { renderApp, signIn } from "@/test/app";
import { FILES_URL, serveFiles } from "@/test/files";
import { server as network } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";
const PAGE = `/servers/${SERVER_ID}`;
const id = (prefix: string, last: number) => `${prefix}_01jd000000000000000000000${last}`;

function makeServerMount(overrides: Partial<ServerMount> = {}): ServerMount {
  return {
    mount_id: "mnt_01jd0000000000000000000001",
    name: "Maps",
    description: "Shared maps",
    target_path: "/mnt/maps",
    read_only: true,
    user_mountable: true,
    enabled: false,
    ...overrides,
  };
}

type User = ReturnType<typeof renderApp>["user"];

function serveServer(overrides: Parameters<typeof makeServer>[0] = {}) {
  network.use(onGet("/api/client/servers/{server_id}", () => json(makeServer(overrides))));
}

/** Opens a row's menu, removes the row and confirms. */
async function removeRow(user: User, menu: string, item: string, confirm: string) {
  await user.click(await screen.findByRole("button", { name: menu }));
  await user.click(await screen.findByRole("menuitem", { name: item }));
  const dialog = await screen.findByRole("alertdialog");
  await user.click(within(dialog).getByRole("button", { name: confirm }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
}

const focused = (element: () => HTMLElement) =>
  waitFor(() => expect(element()).toHaveFocus(), { timeout: 3000 });

describe("the focus after a removal", () => {
  it("ports: the next port, then the button that adds one", async () => {
    signIn();
    serveServer();
    const primary = makeServerAllocation();
    let extra: ServerAllocation[] = [1, 2].map((n) =>
      makeServerAllocation({ id: id("alloc", n + 1), port: 25570 + n, primary: false }),
    );
    network.use(
      onGet("/api/client/servers/{server_id}/allocations", () =>
        json({ data: [primary, ...extra] }),
      ),
      onDelete("/api/client/servers/{server_id}/allocations/{allocation_id}", ({ params }) => {
        extra = extra.filter((port) => port.id !== params.allocation_id);
        return new Response(null, { status: 204 });
      }),
    );
    const { user } = renderApp(`${PAGE}/network`);
    await removeRow(user, "More actions for 203.0.113.5:25571", "Remove", "Remove port");
    await focused(() => screen.getByRole("button", { name: "More actions for 203.0.113.5:25572" }));
    await removeRow(user, "More actions for 203.0.113.5:25572", "Remove", "Remove port");
    await focused(() => screen.getByRole("button", { name: "Add a port" }));
  });

  it("subusers: the next person, then the button that invites one", async () => {
    signIn();
    serveServer();
    let people: Subuser[] = ["a@example.com", "b@example.com"].map((email, n) =>
      makeSubuser({ id: id("sub", n + 1), email, permissions: ["server.details.read"] }),
    );
    network.use(
      onGet("/api/client/servers/{server_id}/subusers", () => json({ data: people })),
      onDelete("/api/client/servers/{server_id}/subusers/{subuser_id}", ({ params }) => {
        people = people.filter((person) => person.id !== params.subuser_id);
        return new Response(null, { status: 204 });
      }),
    );
    const { user } = renderApp(`${PAGE}/subusers`);
    await removeRow(user, "Actions for a@example.com", "Remove", "Remove subuser");
    await focused(() => screen.getByRole("button", { name: "Actions for b@example.com" }));
    await removeRow(user, "Actions for b@example.com", "Remove", "Remove subuser");
    await focused(() => screen.getByRole("button", { name: "Invite a subuser" }));
  });

  it("schedules: the next schedule, then the button that creates one", async () => {
    signIn();
    serveServer();
    let schedules: Schedule[] = ["Nightly", "Weekly"].map((name, n) =>
      makeSchedule({ id: id("sch", n + 1), name }),
    );
    network.use(
      onGet("/api/client/servers/{server_id}/schedules", () => json({ data: schedules })),
      onDelete("/api/client/servers/{server_id}/schedules/{schedule_id}", ({ params }) => {
        schedules = schedules.filter((schedule) => schedule.id !== params.schedule_id);
        return new Response(null, { status: 204 });
      }),
    );
    const { user } = renderApp(`${PAGE}/schedules`);
    await removeRow(user, "More actions for Nightly", "Delete", "Delete schedule");
    await focused(() => screen.getByRole("button", { name: "More actions for Weekly" }));
    await removeRow(user, "More actions for Weekly", "Delete", "Delete schedule");
    await focused(() => screen.getByRole("button", { name: "Create schedule" }));
  });

  it("backups: the next backup, then the heading; the start of a deletion is announced", async () => {
    signIn();
    serveServer({ backup_limit: 10 });
    const backups: Backup[] = ["Monday", "Tuesday"].map((name, n) =>
      makeBackup({ id: id("bkp", n + 1), name }),
    );
    network.use(
      onGet("/api/client/servers/{server_id}/backups", () => json({ data: backups })),
      // The row stays while the backup is being deleted, without its menu.
      onDelete("/api/client/servers/{server_id}/backups/{backup_id}", ({ params }) => {
        const at = backups.findIndex((backup) => backup.id === params.backup_id);
        const found = backups[at];
        if (found !== undefined) backups[at] = { ...found, deletion_state: "pending" };
        return new Response(null, { status: 202 });
      }),
    );
    const { user } = renderApp(`${PAGE}/backups`);
    await removeRow(user, "More actions for Monday", "Delete", "Delete backup");
    await focused(() => screen.getByRole("button", { name: "More actions for Tuesday" }));
    expect(screen.getByText("The deletion of “Monday” has started.")).toHaveAttribute(
      "role",
      "status",
    );
    await removeRow(user, "More actions for Tuesday", "Delete", "Delete backup");
    await focused(() => screen.getByRole("heading", { level: 2, name: "Backups" }));
  });

  it("databases: the next database, then the heading", async () => {
    signIn();
    serveServer({ database_limit: 5 });
    let databases: Database[] = ["s1_one", "s1_two"].map((schema, n) =>
      makeDatabase({ id: id("db", n + 1), schema }),
    );
    network.use(
      onGet("/api/client/servers/{server_id}/databases", () => json({ data: databases })),
      onGet("/api/application/database-hosts", () => json({ data: [], next_cursor: null })),
      onDelete("/api/client/servers/{server_id}/databases/{database_id}", ({ params }) => {
        databases = databases.filter((database) => database.id !== params.database_id);
        return new Response(null, { status: 202 });
      }),
    );
    const { user } = renderApp(`${PAGE}/databases`);
    await removeRow(user, "More actions for s1_one", "Delete", "Delete database");
    await focused(() => screen.getByRole("button", { name: "More actions for s1_two" }));
    await removeRow(user, "More actions for s1_two", "Delete", "Delete database");
    await focused(() => screen.getByRole("heading", { level: 2, name: "Databases" }));
  });

  it("files: the next entry after a deletion, the renamed entry after a rename", async () => {
    signIn();
    let names = ["a.txt", "b.txt"];
    const listings = {
      get "."() {
        return makeEntryList({ entries: names.map((name) => makeEntry({ name })) });
      },
    };
    serveFiles({ listings });
    network.use(
      onDaemonPost("/api/servers/{server_id}/fs/deletions", async ({ request }) => {
        const { paths } = await request.json();
        names = names.filter((name) => !paths.includes(name));
        return json({
          results: paths.map((path) => ({ path, error: null, partial: false, deleted_entries: 1 })),
        });
      }),
      onDaemonPost("/api/servers/{server_id}/fs/moves", async ({ request }) => {
        const { items } = await request.json();
        names = names.map((name) => items.find((item) => item.from === name)?.to ?? name);
        return json({ results: items.map((item) => ({ ...item, error: null })) });
      }),
    );
    const { user } = renderApp(FILES_URL);
    await removeRow(user, "Actions for a.txt", "Delete", "Delete entry");
    await focused(() => screen.getByRole("button", { name: "Actions for b.txt" }));

    await user.click(screen.getByRole("button", { name: "Actions for b.txt" }));
    await user.click(await screen.findByRole("menuitem", { name: "Rename" }));
    const field = await screen.findByLabelText("New name");
    await user.clear(field);
    await user.type(field, "c.txt{Enter}");
    await focused(() => screen.getByRole("button", { name: "Actions for c.txt" }));
  });
});

describe("the focus while a request runs and after it", () => {
  it("settings: Save keeps the focus and sends once", async () => {
    signIn();
    serveServer();
    let sent = 0;
    network.use(
      onPatch("/api/client/servers/{server_id}/settings", async () => {
        sent += 1;
        await delay(150);
        return problem("internal");
      }),
    );
    const { user } = renderApp(`${PAGE}/settings`);
    const form = await screen.findByRole("form", { name: "Name and description" });
    await user.type(within(form).getByLabelText("Name"), "x");
    const save = within(form).getByRole("button", { name: "Save" });
    save.focus();
    await user.keyboard("{Enter}");
    expect(save).toHaveAttribute("aria-disabled", "true");
    expect(save).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(await within(form).findByRole("alert")).toBeInTheDocument();
    expect(save).toHaveFocus();
    expect(sent).toBe(1);
  });

  it("ports: the section's heading after a port became the primary one", async () => {
    signIn();
    serveServer();
    let ports = [
      makeServerAllocation(),
      makeServerAllocation({ id: id("alloc", 2), port: 19132, primary: false }),
    ];
    network.use(
      onGet("/api/client/servers/{server_id}/allocations", () => json({ data: ports })),
      onPost("/api/client/servers/{server_id}/allocations/{allocation_id}/primary", () => {
        ports = ports.map((port) => ({ ...port, primary: !port.primary }));
        return new Response(null, { status: 204 });
      }),
    );
    const { user } = renderApp(`${PAGE}/network`);
    await user.click(
      await screen.findByRole("button", { name: "Make primary: 203.0.113.5:19132" }),
    );
    await focused(() => screen.getByRole("heading", { level: 2, name: "Ports" }));
  });

  it("ports: “Check again” takes the focus when the panel refuses another port", async () => {
    signIn();
    serveServer();
    network.use(
      onGet("/api/client/servers/{server_id}/allocations", () =>
        json({ data: [makeServerAllocation()] }),
      ),
      onPost("/api/client/servers/{server_id}/allocations", () =>
        problem("allocation_limit_reached"),
      ),
    );
    const { user } = renderApp(`${PAGE}/network`);
    await user.click(await screen.findByRole("button", { name: "Add a port" }));
    await focused(() => screen.getByRole("button", { name: "Check again" }));
    await user.keyboard("{Enter}");
    await focused(() => screen.getByRole("button", { name: "Check again" }));
  });

  it("schedules: Run now keeps the focus while the run is going", async () => {
    signIn();
    serveServer();
    let schedule = makeSchedule({ id: id("sch", 1), name: "Nightly", last_run_state: null });
    let runs = 0;
    network.use(
      onGet("/api/client/servers/{server_id}/schedules", () => json({ data: [schedule] })),
      onPost("/api/client/servers/{server_id}/schedules/{schedule_id}/execute", () => {
        runs += 1;
        schedule = { ...schedule, last_run_state: "running" };
        return new Response(null, { status: 202 });
      }),
    );
    const { user } = renderApp(`${PAGE}/schedules`);
    await user.click(await screen.findByRole("button", { name: "Run now: Nightly" }));
    const running = await screen.findByRole("button", { name: "Running…: Nightly" });
    expect(running).toHaveAttribute("aria-disabled", "true");
    expect(running).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(runs).toBe(1);
  });

  it("startup: the first heading after the save bar closed", async () => {
    signIn();
    serveServer();
    network.use(onGet("/api/client/servers/{server_id}/startup", () => json(makeServerStartup())));
    const { user } = renderApp(`${PAGE}/startup`);
    await user.click(await screen.findByRole("switch", { name: "Accept EULA" }));
    await user.click(await screen.findByRole("button", { name: "Discard" }));
    expect(screen.queryByRole("region", { name: "Unsaved changes" })).toBeNull();
    await focused(() => screen.getByRole("heading", { level: 2, name: "Image and command" }));
  });

  it("mounts: the switch of a mount, and the heading after the admin saved", async () => {
    signIn();
    const admin = makeAdminServer();
    serveServer({ ...admin.server, access: "owner" });
    let enabled = false;
    network.use(
      onGet("/api/application/servers/{server_id}", () => json(admin)),
      onGet("/api/client/servers/{server_id}/mounts", () =>
        json({ data: [makeServerMount({ enabled })] }),
      ),
      onPut("/api/client/servers/{server_id}/mounts/{mount_id}", async () => {
        await delay(100);
        enabled = !enabled;
        return json(makeServerMount({ enabled }));
      }),
      onGet("/api/application/servers/{server_id}/mounts", () =>
        json({ data: [makeServerMount({ enabled })] }),
      ),
      onPut("/api/application/servers/{server_id}/mounts", () =>
        json({ data: [makeServerMount({ enabled: false })] }),
      ),
    );
    const { user } = renderApp(`${PAGE}/mounts`);
    const own = await screen.findByRole("checkbox", { name: "Maps Enabled" });
    own.focus();
    await user.keyboard(" ");
    expect(own).toHaveAttribute("aria-disabled", "true");
    await waitFor(() => expect(own).toBeChecked());
    expect(own).toHaveFocus();

    await user.click(screen.getByRole("switch", { name: "Show admin sections" }));
    const save = await screen.findByRole("button", { name: "Save mounts" });
    await user.click(screen.getByRole("checkbox", { name: /^Maps/ }));
    await user.click(save);
    await focused(() => screen.getByRole("heading", { level: 2, name: "Mounts" }));
  });
});

describe("the switch of the admin sections", () => {
  // The admin's list takes the place of the owner's on these two tabs.
  it.each([
    ["databases", "/api/application/servers/{server_id}/databases"],
    ["mounts", "/api/application/servers/{server_id}/mounts"],
  ] as const)("keeps the focus on %s", async (tab, list) => {
    signIn();
    const admin = makeAdminServer();
    serveServer({ ...admin.server, access: "owner" });
    network.use(
      onGet("/api/application/servers/{server_id}", () => json(admin)),
      onGet(list, () => json({ data: [] })),
      onGet("/api/client/servers/{server_id}/databases", () => json({ data: [] })),
      onGet("/api/client/servers/{server_id}/mounts", () => json({ data: [] })),
      onGet("/api/application/database-hosts", () => json({ data: [], next_cursor: null })),
    );
    const { user } = renderApp(`${PAGE}/${tab}`);
    const toggle = await screen.findByRole("switch", { name: "Show admin sections" });
    toggle.focus();
    await user.keyboard(" ");
    await waitFor(() =>
      expect(screen.getByRole("switch", { name: "Show admin sections" })).toBeChecked(),
    );
    expect(screen.getByRole("switch", { name: "Show admin sections" })).toHaveFocus();
    await user.keyboard(" ");
    expect(screen.getByRole("switch", { name: "Show admin sections" })).toHaveFocus();
  });

  it("shows the owner's databases below the error when only the admin data fails", async () => {
    signIn();
    const admin = makeAdminServer();
    serveServer({ ...admin.server, access: "admin", database_limit: 5 });
    network.use(
      onGet("/api/application/servers/{server_id}", () => problem("internal")),
      onGet("/api/application/database-hosts", () => json({ data: [], next_cursor: null })),
      onGet("/api/client/servers/{server_id}/databases", () =>
        json({ data: [makeDatabase({ schema: "s1_kept" })] }),
      ),
    );
    renderApp(`${PAGE}/databases`);
    const error = await screen.findByText("The admin sections could not be loaded");
    const row = await screen.findByRole("rowheader", { name: "s1_kept" });
    expect(error.compareDocumentPosition(row)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
  });
});

describe("the last report of a node that does not respond", () => {
  it("never says that a port is in use now", async () => {
    signIn();
    serveServer({ node_online: false });
    network.use(
      onGet("/api/client/servers/{server_id}/allocations", () =>
        json({ data: [makeServerAllocation({ running: true })] }),
      ),
    );
    renderApp(`${PAGE}/network`);
    expect(await screen.findByText("Use unknown")).toBeInTheDocument();
    expect(screen.queryByText("In use by the running server")).not.toBeInTheDocument();
  });

  it("shows a backup's progress as the last report", async () => {
    signIn();
    serveServer({ node_online: false });
    network.use(
      onGet("/api/client/servers/{server_id}/backups", () =>
        json({
          data: [
            makeBackup({
              name: "Nightly",
              state: "running",
              progress: {
                operation_id: "op_1",
                bytes_done: 1024,
                bytes_total: 4096,
                permille: 250,
                updated_at: "2026-11-24T10:00:00Z",
              },
            }),
          ],
        }),
      ),
    );
    renderApp(`${PAGE}/backups`);
    expect(await screen.findByText("Last report: 1 KiB of 4 KiB")).toBeInTheDocument();
    expect(screen.getByRole("progressbar", { name: "Progress of Nightly" })).toHaveAttribute(
      "data-dim",
    );
  });
});

it.each(["files?path=.", "files/edit?path=server.properties"])(
  "a suspended server says so on %s too",
  async (address) => {
    signIn();
    serveFiles({});
    serveServer({ suspended: true });
    renderApp(`${PAGE}/${address}`);
    expect(await screen.findByText("This server is suspended")).toBeInTheDocument();
  },
);
