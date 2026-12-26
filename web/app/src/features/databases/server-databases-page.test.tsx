// SPEC-0007 AC-15 (databases), TASK-0065 AC-1, AC-2, T-B07: the server
// databases page with connection details, the password behind its own
// permission (never cached or stored), rotate, delete and create.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Database } from "@/features/databases/database-model";
import type { Server } from "@/lib/api";
import { makeServer, makeUser } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPost, problem, type RequestBody } from "@/mocks/http";
import {
  databaseStates,
  makeDatabase,
  makeDatabaseHost,
  makeOperation,
} from "@/mocks/schedule-db-fixtures";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";
const PAGE = `/servers/${SERVER_ID}/databases`;
const PASSWORD = "Zq8xMock0Password0Value0123456789";
const ALL = [
  "server.details.read",
  "server.databases.read",
  "server.databases.create",
  "server.databases.update",
  "server.databases.delete",
  "server.databases.view_password",
];

const player = makeUser({
  id: "usr_01jd0000000000000000000002",
  username: "player",
  root_admin: false,
});

function serve({
  databases = databaseStates(),
  server = {},
}: {
  databases?: Database[];
  server?: Partial<Server>;
} = {}) {
  network.use(
    onGet("/api/client/servers/{server_id}", () =>
      json(makeServer({ database_limit: 5, effective_permissions: ALL, ...server })),
    ),
    onGet("/api/client/servers/{server_id}/databases", () => json({ data: databases })),
    onGet(
      "/api/client/servers/{server_id}/databases/{database_id}/operations/{operation_id}",
      ({ params }) =>
        json(
          makeOperation({
            id: params.operation_id,
            database_id: params.database_id,
            kind: "rotate",
            state: "unknown",
            phase: "none",
            attempt: 2,
            next_attempt_at: "2026-11-24T10:05:00Z",
          }),
        ),
    ),
    onGet("/api/application/database-hosts", () =>
      json({ data: [makeDatabaseHost()], next_cursor: null }),
    ),
  );
}

type Clicker = { click: (element: Element) => Promise<void> };

/** The database rows of the table (TASK-0311), without the head and the expansions. */
async function databaseRows(name = "Databases of Lobby"): Promise<HTMLElement[]> {
  const table = await screen.findByRole("table", { name });
  return [...table.querySelectorAll<HTMLElement>("tr[data-database]")];
}

/** Opens a row's expansion and returns it. */
async function expandRow(user: Clicker, name: string): Promise<HTMLElement> {
  const toggle = await screen.findByRole("button", { name: `Details of ${name}` });
  await user.click(toggle);
  const details = document.getElementById(toggle.getAttribute("aria-controls") ?? "");
  if (details === null) throw new Error(`no expansion for ${name}`);
  return details;
}

/** Opens a row's menu; resolves to the menu item. */
async function menuItem(user: Clicker, name: string, item: string): Promise<HTMLElement> {
  await user.click(await screen.findByRole("button", { name: `More actions for ${name}` }));
  return screen.findByRole("menuitem", { name: item });
}

describe("/servers/$serverId/databases (AC-15)", () => {
  // AC: SPEC-0007 AC-15
  it("lists every state with connection details, operation progress and errors", async () => {
    signIn();
    serve();
    const { user } = renderApp(PAGE);
    const rows = await databaseRows();
    expect(rows).toHaveLength(3);
    const ready = rows[0] as HTMLElement;
    expect(within(ready).getByText("Ready")).toBeInTheDocument();
    expect(within(ready).getByText("10.0.0.5:3306")).toBeInTheDocument();
    expect(within(ready).getByText("uq3h7k2mf_a1b2c3d4e5")).toBeInTheDocument();
    // Task: TASK-0311 AC-01
    // One line per database; the connection facts sit in the row's expansion.
    expect(ready).not.toHaveTextContent("jdbc:");
    const readyDetails = await expandRow(user, "sq3h7k2mf_luckperms");
    expect(readyDetails).toBeVisible();
    expect(
      within(readyDetails).getByText("jdbc:mysql://10.0.0.5:3306/sq3h7k2mf_luckperms"),
    ).toBeInTheDocument();
    expect(readyDetails).toHaveTextContent("(any address)");
    const rotating = rows[1] as HTMLElement;
    expect(within(rotating).getByText("Changing the password")).toBeInTheDocument();
    // The change in progress stays on the row.
    expect(
      await within(rotating).findByText(
        /^The database host did not confirm the last step\. Attempt 2/,
      ),
    ).toBeInTheDocument();
    expect(within(rotating).queryByRole("button", { name: /^Show password/ })).toBeNull();
    const rotatingName = rotating.querySelector("[data-database-name]")?.textContent ?? "";
    const rotateItem = await menuItem(user, rotatingName, "Change password");
    expect(rotateItem).toHaveAttribute("aria-disabled", "true");
    expect(rotateItem).toHaveAccessibleDescription(
      "Wait until the panel has finished the current change.",
    );
    await user.keyboard("{Escape}");
    const failed = rows[2] as HTMLElement;
    expect(failed.querySelector("[data-row-flag]")).toHaveTextContent(
      "The details say why it failed.",
    );
    expect(await expandRow(user, "sq3h7k2mf_plan")).toHaveTextContent(
      "The database could not be set up: The panel could not connect to the database host",
    );
    expect(await menuItem(user, "sq3h7k2mf_plan", "Delete")).not.toHaveAttribute("aria-disabled");
    await user.keyboard("{Escape}");
    expect(screen.getByText("3 of 5 databases used")).toBeInTheDocument();
  });

  // AC: SPEC-0007 AC-15
  it("shows the password only on request, never caches or stores it, and hides it again", async () => {
    signIn();
    serve({ databases: [makeDatabase()] });
    let reads = 0;
    network.use(
      onGet("/api/client/servers/{server_id}/databases/{database_id}/password", () => {
        reads += 1;
        return json({ password: PASSWORD });
      }),
    );
    const { user, queryClient } = renderApp(PAGE);
    const show = await screen.findByRole("button", { name: "Show password: sq3h7k2mf_luckperms" });
    expect(screen.queryByText(PASSWORD)).toBeNull();
    expect(reads).toBe(0);
    await user.click(show);
    expect(await screen.findByText(PASSWORD)).toBeInTheDocument();
    expect(reads).toBe(1);
    expect(serializedQueryCache(queryClient)).not.toContain(PASSWORD);
    expect(JSON.stringify({ ...window.localStorage })).not.toContain(PASSWORD);
    expect(JSON.stringify({ ...window.sessionStorage })).not.toContain(PASSWORD);
    await user.click(screen.getByRole("button", { name: "Hide password: sq3h7k2mf_luckperms" }));
    expect(screen.queryByText(PASSWORD)).toBeNull();
    expect(
      screen.getByRole("button", { name: "Show password: sq3h7k2mf_luckperms" }),
    ).toBeInTheDocument();
  });

  // AC: SPEC-0007 AC-15
  it("hides show, rotate and delete without their permissions (update without view, view without update)", async () => {
    signIn(player);
    serve({
      databases: [makeDatabase()],
      server: {
        access: "subuser",
        effective_permissions: [
          "server.details.read",
          "server.databases.read",
          "server.databases.update",
        ],
      },
    });
    const first = renderApp(PAGE);
    const row = (await databaseRows())[0] as HTMLElement;
    expect(within(row).queryByRole("button", { name: /^Show password/ })).toBeNull();
    expect(
      await menuItem(first.user, "sq3h7k2mf_luckperms", "Change password"),
    ).not.toHaveAttribute("aria-disabled");
    expect(screen.queryByRole("menuitem", { name: "Delete" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Create database" })).toBeNull();
    first.unmount();

    serve({
      databases: [makeDatabase()],
      server: {
        access: "subuser",
        effective_permissions: [
          "server.details.read",
          "server.databases.read",
          "server.databases.view_password",
        ],
      },
    });
    renderApp(PAGE);
    const viewer = (await databaseRows())[0] as HTMLElement;
    expect(
      within(viewer).getByRole("button", { name: "Show password: sq3h7k2mf_luckperms" }),
    ).toBeInTheDocument();
    // Without update or delete there is no row menu.
    expect(
      within(viewer).queryByRole("button", { name: "More actions for sq3h7k2mf_luckperms" }),
    ).toBeNull();
  });

  // AC: SPEC-0007 AC-15
  it("rotates and deletes with confirmation", async () => {
    signIn();
    serve({ databases: [makeDatabase()] });
    let rotated = false;
    let deleted = false;
    network.use(
      onPost("/api/client/servers/{server_id}/databases/{database_id}/password", () => {
        rotated = true;
        return json(makeOperation({ kind: "rotate", state: "pending", phase: "none" }), 202);
      }),
      onDelete("/api/client/servers/{server_id}/databases/{database_id}", () => {
        deleted = true;
        return problem("database_busy");
      }),
    );
    const { user } = renderApp(PAGE);
    await user.click(await menuItem(user, "sq3h7k2mf_luckperms", "Change password"));
    const rotate = await screen.findByRole("alertdialog", {
      name: "Change the password of sq3h7k2mf_luckperms?",
    });
    expect(rotate).toHaveTextContent("The old password stops working right away");
    await user.click(within(rotate).getByRole("button", { name: "Change password" }));
    await waitFor(() => expect(rotated).toBe(true));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    await user.click(await menuItem(user, "sq3h7k2mf_luckperms", "Delete"));
    const remove = await screen.findByRole("alertdialog", { name: "Delete sq3h7k2mf_luckperms?" });
    await user.click(within(remove).getByRole("button", { name: "Delete database" }));
    await waitFor(() => expect(deleted).toBe(true));
    expect(
      await within(remove).findByText(
        "The database is busy with another change or not ready. Try again when it is ready.",
      ),
    ).toBeInTheDocument();
  });

  // AC: SPEC-0007 AC-15
  it("validates and creates a database, mapping conflict and limit refusals", async () => {
    signIn();
    serve({ databases: [] });
    const bodies: RequestBody<"/api/client/servers/{server_id}/databases", "post">[] = [];
    network.use(
      onPost("/api/client/servers/{server_id}/databases", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        if (bodies.length === 1) return problem("conflict");
        if (bodies.length === 2) return problem("database_limit_reached");
        return json(makeDatabase({ state: "creating", schema: `sq3h7k2mf_${body.name}` }), 202);
      }),
    );
    const { user } = renderApp(PAGE);
    expect(await screen.findByText("No databases yet")).toBeInTheDocument();
    const trigger = screen.getByRole("button", { name: "Create database" });
    await user.click(trigger);
    const dialog = await screen.findByRole("dialog", { name: "Create a database for Lobby" });
    const name = within(dialog).getByLabelText("Name");
    await user.type(name, "Luck`Perms;");
    await user.clear(within(dialog).getByLabelText("Connections from"));
    await user.type(within(dialog).getByLabelText("Connections from"), "evil.example.com");
    await user.click(within(dialog).getByRole("button", { name: "Create database" }));
    expect(
      within(dialog).getByText("Use 1 to 48 lowercase letters, digits or underscores."),
    ).toBeInTheDocument();
    expect(within(dialog).getByText(/Enter % for any address/)).toBeInTheDocument();
    expect(name).toHaveFocus();
    expect(bodies).toHaveLength(0);
    await user.clear(name);
    await user.type(name, "luckperms");
    await user.clear(within(dialog).getByLabelText("Connections from"));
    await user.type(within(dialog).getByLabelText("Connections from"), "10.0.0.0/24");
    await user.click(within(dialog).getByRole("button", { name: "Create database" }));
    expect(
      await within(dialog).findByText("A database with this name already exists on the host."),
    ).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Create database" }));
    expect(
      await within(dialog).findByText(
        "The server has reached its database limit. Delete a database or ask an admin to raise the limit.",
      ),
    ).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Create database" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(bodies[2]).toEqual({ name: "luckperms", remote: "10.0.0.0/24", max_connections: 0 });
    expect(
      await screen.findByText("The database “sq3h7k2mf_luckperms” is being created."),
    ).toBeInTheDocument();
    expect(trigger).toHaveFocus();
  });

  // AC: SPEC-0007 AC-15
  it("explains databases turned off, the full limit and a missing host", async () => {
    signIn();
    serve({ databases: [], server: { database_limit: 0 } });
    network.use(
      onGet("/api/application/database-hosts", () => json({ data: [], next_cursor: null })),
    );
    const first = renderApp(PAGE);
    expect(await screen.findByText(/Databases are turned off for this server/)).toBeInTheDocument();
    // §3.10 (TASK-0298): one empty state, no second notice.
    expect(await screen.findByRole("heading", { name: "Databases are turned off" })).toBeVisible();
    expect(document.querySelector("[data-notice=databases-disabled]")).toBeNull();
    expect(await screen.findByText("No database host is set up")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Create database" })).toBeNull();
    first.unmount();

    serve({ databases: [makeDatabase()], server: { database_limit: 1 } });
    renderApp(PAGE);
    expect(
      await screen.findByText("The database limit is reached. Delete a database or ask an admin."),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Create database" })).toBeDisabled();
  });

  // AC: SPEC-0007 AC-15
  it("renders names as text (T-B07) and German long texts", async () => {
    signIn();
    serve({
      databases: [makeDatabase({ host_name: "<img src=x onerror=alert(1)>Host" })],
    });
    const { user } = renderApp(PAGE, { locale: "de" });
    await user.click(await screen.findByRole("button", { name: "Details zu sq3h7k2mf_luckperms" }));
    expect(await screen.findByText("<img src=x onerror=alert(1)>Host")).toBeInTheDocument();
    // The header shows the server's own picture; the markup added no element.
    expect(document.querySelector("main img:not([data-slot=server-thumb])")).toBeNull();
    expect(document.querySelector("[onerror]")).toBeNull();
    expect(screen.getByText("1 von 5 Datenbanken belegt")).toBeInTheDocument();
  });

  // AC: SPEC-0007 AC-15
  it("hides a shown password when a rotation completes before the next list read (review F4)", async () => {
    signIn();
    // The list never shows `rotating`: the rotation settles before any refetch.
    serve({ databases: [makeDatabase()] });
    let reads = 0;
    network.use(
      onGet("/api/client/servers/{server_id}/databases/{database_id}/password", () => {
        reads += 1;
        return json({ password: PASSWORD });
      }),
      onPost("/api/client/servers/{server_id}/databases/{database_id}/password", () =>
        json(makeOperation({ kind: "rotate", state: "succeeded", phase: "verified" }), 202),
      ),
    );
    const { user } = renderApp(PAGE);
    await user.click(
      await screen.findByRole("button", { name: "Show password: sq3h7k2mf_luckperms" }),
    );
    expect(await screen.findByText(PASSWORD)).toBeInTheDocument();
    await user.click(await menuItem(user, "sq3h7k2mf_luckperms", "Change password"));
    const confirm = await screen.findByRole("alertdialog");
    await user.click(within(confirm).getByRole("button", { name: "Change password" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(screen.queryByText(PASSWORD)).toBeNull();
    expect(screen.queryByRole("button", { name: /^Copy password/ })).toBeNull();
    // A new explicit Show is needed; nothing was read again on its own.
    expect(reads).toBe(1);
    expect(
      screen.getByRole("button", { name: "Show password: sq3h7k2mf_luckperms" }),
    ).toBeEnabled();
  });

  // AC: SPEC-0007 AC-15
  it("drops a password read that is still in flight when a rotation starts (review F4)", async () => {
    signIn();
    serve({ databases: [makeDatabase()] });
    let release: (() => void) | undefined;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    network.use(
      onGet("/api/client/servers/{server_id}/databases/{database_id}/password", async () => {
        await gate;
        return json({ password: PASSWORD });
      }),
      onPost("/api/client/servers/{server_id}/databases/{database_id}/password", () =>
        json(makeOperation({ kind: "rotate", state: "succeeded", phase: "verified" }), 202),
      ),
    );
    const { user } = renderApp(PAGE);
    await user.click(
      await screen.findByRole("button", { name: "Show password: sq3h7k2mf_luckperms" }),
    );
    expect(
      await screen.findByRole("button", { name: "Loading…: sq3h7k2mf_luckperms" }),
    ).toBeInTheDocument();
    await user.click(await menuItem(user, "sq3h7k2mf_luckperms", "Change password"));
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", {
        name: "Change password",
      }),
    );
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    release?.();
    // Give the late answer time to arrive; it must not be shown.
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(screen.queryByText(PASSWORD)).toBeNull();
    expect(
      screen.getByRole("button", { name: "Show password: sq3h7k2mf_luckperms" }),
    ).toBeInTheDocument();
  });

  // AC: SPEC-0007 AC-15
  it("explains a failed operation read and recovers on retry (review F8)", async () => {
    signIn();
    serve({
      databases: [
        makeDatabase({ state: "creating", current_operation_id: "dbo_01jd0000000000000000000007" }),
      ],
    });
    let fail = true;
    network.use(
      onGet(
        "/api/client/servers/{server_id}/databases/{database_id}/operations/{operation_id}",
        ({ params }) =>
          fail
            ? problem("internal")
            : json(
                makeOperation({
                  id: params.operation_id,
                  database_id: params.database_id,
                  state: "running",
                  phase: "schema_created",
                }),
              ),
      ),
    );
    const { user } = renderApp(PAGE);
    expect(
      await screen.findByText(
        "The progress of this change could not be loaded: An unexpected error occurred on the panel.",
      ),
    ).toBeInTheDocument();
    // The listed state stays visible.
    expect(screen.getByText("Being created")).toBeInTheDocument();
    fail = false;
    await user.click(screen.getByRole("button", { name: "Load the progress again" }));
    expect(await screen.findByText("Last step: database created")).toBeInTheDocument();
    expect(screen.queryByText(/could not be loaded/)).toBeNull();
  });
});
