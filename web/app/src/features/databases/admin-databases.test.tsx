// SPEC-0007 AC-15 (admin), TASK-0065 AC-1, AC-2, T-B07: database hosts with
// the write-only admin password, test, edit with immutable host and port,
// delete in use; orphaned databases with cleanup and forget; the admin server
// page's database limit and databases; one message per error code of every
// SPEC-0007 operation.
import { operationErrors } from "@halvo/api-client";
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { DatabaseHost, DatabaseHostTestResult } from "@/features/databases/database-model";
import type { AdminServer } from "@/lib/api";
import { activateLocale, i18n } from "@/lib/i18n";
import { problemMessage } from "@/lib/problem-messages";
import { makeAdminServer, makeEggRecord, makeNode } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPatch, onPost, problem, type RequestBody } from "@/mocks/http";
import { clientServerFor } from "@/mocks/merged-server-page";
import {
  makeDatabase,
  makeDatabaseHost,
  makeOperation,
  makeOrphan,
} from "@/mocks/schedule-db-fixtures";
import { renderApp, signIn } from "@/test/app";
import { serveEggs } from "@/test/eggs";
import { server as network } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";
const ADMIN_PASSWORD = "Adm1nMockSecret-never-shown";

/** Every operation of SPEC-0007 § Contract delta (31) plus the changed feature limits. */
const SPEC0007_OPERATIONS = [
  "listSchedules",
  "createSchedule",
  "getSchedule",
  "updateSchedule",
  "deleteSchedule",
  "createScheduleTask",
  "updateScheduleTask",
  "deleteScheduleTask",
  "executeSchedule",
  "listScheduleRuns",
  "listDatabases",
  "createDatabase",
  "rotateDatabasePassword",
  "getDatabasePassword",
  "getDatabaseOperation",
  "deleteDatabase",
  "previewCron",
  "listDatabaseHosts",
  "createDatabaseHost",
  "getDatabaseHost",
  "updateDatabaseHost",
  "deleteDatabaseHost",
  "testDatabaseHost",
  "listAdminDatabases",
  "createAdminDatabase",
  "deleteAdminDatabase",
  "rotateAdminDatabasePassword",
  "getAdminDatabaseOperation",
  "listOrphanedDatabases",
  "cleanupOrphanedDatabase",
  "forgetOrphanedDatabase",
  "updateServerFeatureLimits",
] as const;

describe("error messages (TASK-0065 AC-2)", () => {
  // AC: SPEC-0007 AC-15
  it("has its own text for every error code of every SPEC-0007 operation", () => {
    activateLocale("en");
    const missing: string[] = [];
    for (const operation of SPEC0007_OPERATIONS) {
      const codes = operationErrors[operation];
      expect(codes, operation).toBeDefined();
      for (const code of codes ?? []) {
        if (problemMessage(i18n, code) === code) missing.push(`${operation}: ${code}`);
      }
    }
    expect(missing).toEqual([]);
    // Run-step codes outside the operations (D36, D52) have texts too.
    for (const code of [
      "console_write_uncertain",
      "schedule_authority_lost",
      "schedule_step_timeout",
      "database_cleanup_failed",
      "database_host_changed",
    ]) {
      expect(problemMessage(i18n, code)).not.toBe(code);
    }
  });
});

function serveHosts(hosts: DatabaseHost[]) {
  network.use(
    onGet("/api/application/database-hosts", () => json({ data: hosts, next_cursor: null })),
    onGet("/api/application/nodes", () =>
      json({
        data: [
          makeNode(),
          makeNode({
            id: "node_01jd0000000000000000000002",
            name: "Rechenzentrum-Frankfurt-Nord-Erweiterungsknoten-02",
          }),
        ],
        next_cursor: null,
      }),
    ),
  );
}

type Clicker = { click: (element: Element) => Promise<void> };

/** Opens a table row's expansion (TASK-0311) and returns it. */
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

describe("/admin/database-hosts (AC-15, P-INFRA-05)", () => {
  // AC: SPEC-0007 AC-15
  it("lists hosts with engine, TLS warnings, nodes and container access, and tests one", async () => {
    signIn();
    serveHosts([
      makeDatabaseHost(),
      makeDatabaseHost({
        id: "dbh_01jd0000000000000000000002",
        name: "<b>Extern</b>",
        engine: "mysql",
        version: "8.0.40",
        grant_escape: "literal",
        tls_mode: "required",
        node_ids: [],
        container_access: [],
        max_databases: null,
        database_count: 0,
      }),
    ]);
    network.use(
      onPost("/api/application/database-hosts/{host_id}/test", ({ params }) => {
        const ok: DatabaseHostTestResult = {
          ok: true,
          engine: "mariadb",
          version: "10.11.9",
          grant_escape: "escaped",
          error_type: null,
        };
        const failed: DatabaseHostTestResult = {
          ok: false,
          engine: null,
          version: null,
          grant_escape: null,
          error_type: "urn:halvo:problem:database_host_unsupported",
        };
        return json(params.host_id === "dbh_01jd0000000000000000000001" ? ok : failed);
      }),
    );
    const { user } = renderApp("/admin/database-hosts");
    const table = await screen.findByRole("table", { name: "Database hosts" });
    const rows = [...table.querySelectorAll<HTMLElement>("tr[data-host]")];
    expect(rows).toHaveLength(2);
    // Task: TASK-0311 AC-01
    // One line per host: name, engine, address, TLS, databases, nodes and Edit.
    const first = rows[0] as HTMLElement;
    expect(within(first).getByRole("rowheader")).toHaveTextContent("MariaDB auf Knoten 1");
    expect(within(first).getByText("MariaDB 10.11.9")).toBeInTheDocument();
    expect(first).toHaveTextContent("3 of 50");
    expect(first.querySelector("[data-tls=disabled]")).not.toBeNull();
    expect(
      within(first).getByRole("button", { name: "Edit MariaDB auf Knoten 1" }),
    ).toBeInTheDocument();
    const firstDetails = await expandRow(user, "MariaDB auf Knoten 1");
    expect(firstDetails.querySelector("[data-warning=tls-disabled]")).not.toBeNull();
    expect(firstDetails).toHaveTextContent("node-1: 10.0.0.5:3306");
    expect(firstDetails).toHaveTextContent("(password stored)");
    expect(firstDetails).toHaveTextContent("The host still has databases; delete them first.");
    expect(table).not.toHaveTextContent(ADMIN_PASSWORD);
    const remove = await menuItem(user, "MariaDB auf Knoten 1", "Delete");
    expect(remove).toHaveAttribute("aria-disabled", "true");
    expect(remove).toHaveAccessibleDescription("The host still has databases; delete them first.");
    await user.keyboard("{Escape}");
    const second = rows[1] as HTMLElement;
    expect(second.querySelector("b")).toBeNull();
    expect(second).toHaveTextContent("All nodes");
    expect(second).toHaveTextContent("0 (no limit)");
    const secondDetails = await expandRow(user, "<b>Extern</b>");
    expect(secondDetails.querySelector("[data-warning=tls-required]")).not.toBeNull();
    await user.click(await menuItem(user, "MariaDB auf Knoten 1", "Test"));
    expect(
      await within(firstDetails).findByText("The connection works: MariaDB 10.11.9."),
    ).toBeInTheDocument();
    await user.click(await menuItem(user, "<b>Extern</b>", "Test"));
    expect(
      await within(secondDetails).findByText(/runs an unsupported version/),
    ).toBeInTheDocument();
    expect(second.querySelector("[data-row-flag]")).toHaveTextContent(
      "The details say why the test failed.",
    );
  });

  // AC: SPEC-0007 AC-15
  it("shows the empty and error states", async () => {
    signIn();
    serveHosts([]);
    const first = renderApp("/admin/database-hosts");
    expect(await screen.findByText("No database host yet")).toBeInTheDocument();
    first.unmount();
    network.use(onGet("/api/application/database-hosts", () => problem("internal")));
    renderApp("/admin/database-hosts");
    expect(await screen.findByText("The database hosts could not be loaded")).toBeInTheDocument();
  });

  // AC: SPEC-0007 AC-15
  it("adds a host with a write-only password, node binding and container access", async () => {
    signIn();
    serveHosts([]);
    const bodies: RequestBody<"/api/application/database-hosts", "post">[] = [];
    network.use(
      onPost("/api/application/database-hosts", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        if (bodies.length === 1) return problem("container_access_protected");
        return json(makeDatabaseHost({ name: body.name }), 201);
      }),
    );
    const { user } = renderApp("/admin/database-hosts");
    await user.click(await screen.findByRole("button", { name: "Add host" }));
    const dialog = await screen.findByRole("dialog", { name: "Add a database host" });
    await user.click(within(dialog).getByRole("button", { name: "Add host" }));
    expect(within(dialog).getByText("Enter a name with 1 to 191 characters.")).toBeInTheDocument();
    expect(within(dialog).getByText("Enter the admin password.")).toBeInTheDocument();
    await user.type(within(dialog).getByLabelText("Name"), "Lokal");
    await user.type(within(dialog).getByLabelText("Host"), "10.0.0.5");
    await user.type(within(dialog).getByLabelText("Admin user"), "halvo_admin");
    const password = within(dialog).getByLabelText("Admin password");
    expect(password).toHaveAttribute("type", "password");
    await user.type(password, ADMIN_PASSWORD);
    await user.selectOptions(within(dialog).getByLabelText("TLS"), "disabled");
    expect(within(dialog).getByText(/The connection is not encrypted/)).toBeInTheDocument();
    await user.click(within(dialog).getByLabelText("Allow private and loopback addresses"));
    await user.click(await within(dialog).findByLabelText("node-1"));
    await user.click(within(dialog).getByRole("button", { name: "Add container access" }));
    await user.selectOptions(within(dialog).getByLabelText("Node"), "node-1");
    await user.type(within(dialog).getByLabelText("Local IP address"), "10.0.0.5");
    await user.click(within(dialog).getByRole("button", { name: "Add host" }));
    expect(
      await within(dialog).findByText(/An entry points at a protected port of the panel/),
    ).toBeInTheDocument();
    expect(bodies[0]).toEqual({
      name: "Lokal",
      host: "10.0.0.5",
      port: 3306,
      admin_user: "halvo_admin",
      admin_password: ADMIN_PASSWORD,
      max_databases: null,
      tls_mode: "disabled",
      allow_private_network: true,
      node_ids: ["node_01jd0000000000000000000001"],
      container_access: [
        { node_id: "node_01jd0000000000000000000001", address: "10.0.0.5", port: 3306 },
      ],
    });
    await user.click(within(dialog).getByRole("button", { name: "Add host" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(await screen.findByText("The host “Lokal” was added.")).toBeInTheDocument();
  });

  // AC: SPEC-0007 AC-15
  it("edits a host in use: host and port fixed, an empty password is not sent", async () => {
    signIn();
    serveHosts([makeDatabaseHost()]);
    const bodies: unknown[] = [];
    network.use(
      onPatch("/api/application/database-hosts/{host_id}", async ({ request }) => {
        bodies.push(await request.json());
        return json(makeDatabaseHost());
      }),
    );
    const { user } = renderApp("/admin/database-hosts");
    await user.click(await screen.findByRole("button", { name: "Edit MariaDB auf Knoten 1" }));
    const dialog = await screen.findByRole("dialog", { name: "Edit MariaDB auf Knoten 1" });
    expect(within(dialog).getByLabelText("Host")).toHaveAttribute("readonly");
    expect(within(dialog).getByText("Fixed while the host has databases.")).toBeInTheDocument();
    expect(within(dialog).getByLabelText("New admin password (optional)")).toHaveValue("");
    await user.click(within(dialog).getByRole("button", { name: "Save host" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    const body = bodies[0] as Record<string, unknown>;
    expect(body).not.toHaveProperty("admin_password");
    expect(body).not.toHaveProperty("host");
    expect(body).not.toHaveProperty("port");
    expect(body).not.toHaveProperty("ca_pem");
  });
});

describe("/admin/database-hosts/orphaned (D43, D54, D55)", () => {
  // AC: SPEC-0007 AC-15
  it("retries the cleanup and forgets an orphan after confirmation", async () => {
    signIn();
    const orphans = [
      makeOrphan(),
      makeOrphan({
        id: "db_01jd0000000000000000000098",
        schema: "s7x9w2k4p_busy",
        current_operation_id: "dbo_01jd0000000000000000000009",
      }),
    ];
    let cleaned = "";
    let forgotten = "";
    network.use(
      onGet("/api/application/databases/orphaned", () =>
        json({ data: orphans, next_cursor: null }),
      ),
      onPost("/api/application/databases/orphaned/{database_id}/cleanup", ({ params }) => {
        cleaned = params.database_id;
        return json(makeOperation({ kind: "delete", state: "pending", phase: "none" }), 202);
      }),
      onDelete("/api/application/databases/orphaned/{database_id}", ({ params }) => {
        forgotten = params.database_id;
        return new Response(null, { status: 204 });
      }),
    );
    const { user } = renderApp("/admin/database-hosts/orphaned");
    const card = await screen.findByRole("article", {
      name: "s7x9w2k4p_altes_hub_netzwerk_statistiken",
    });
    expect(card).toHaveTextContent("Altes-Hub-Netzwerk-aus-der-Beta-Phase");
    expect(card).toHaveTextContent("The panel could not connect to the database host");
    const busy = screen.getByRole("article", { name: "s7x9w2k4p_busy" });
    // A cleanup that runs keeps the focus on its button and starts no second one (TASK-0758).
    const running = within(busy).getByRole("button", { name: "Retry cleanup: s7x9w2k4p_busy" });
    expect(running).toBeEnabled();
    expect(running).toHaveAttribute("aria-disabled", "true");
    expect(running).toHaveAccessibleDescription();
    await user.click(running);
    expect(cleaned).toBe("");
    expect(within(busy).getByRole("button", { name: "Forget: s7x9w2k4p_busy" })).toBeDisabled();
    await user.click(
      within(card).getByRole("button", {
        name: "Retry cleanup: s7x9w2k4p_altes_hub_netzwerk_statistiken",
      }),
    );
    await waitFor(() => expect(cleaned).toBe("db_01jd0000000000000000000099"));
    await user.click(
      within(card).getByRole("button", {
        name: "Forget: s7x9w2k4p_altes_hub_netzwerk_statistiken",
      }),
    );
    const confirm = await screen.findByRole("alertdialog");
    expect(confirm).toHaveTextContent("The database and its user stay on the host");
    await user.click(within(confirm).getByRole("button", { name: "Forget database" }));
    await waitFor(() => expect(forgotten).toBe("db_01jd0000000000000000000099"));
  });

  // AC: SPEC-0007 AC-15
  it("shows the empty state", async () => {
    signIn();
    network.use(
      onGet("/api/application/databases/orphaned", () => json({ data: [], next_cursor: null })),
    );
    renderApp("/admin/database-hosts/orphaned");
    expect(await screen.findByText(/No orphaned databases/)).toBeInTheDocument();
  });
});

describe("admin server page databases (D22, Behavior § 3)", () => {
  function serveAdmin(value: AdminServer) {
    network.use(
      onGet("/api/application/servers/{server_id}", () => json(value)),
      // TASK-0435: the merged server page reads the server through the client API too.
      clientServerFor(value),
      onGet("/api/application/nodes/{node_id}/allocations", () =>
        json({ data: [], next_cursor: null }),
      ),
    );
    serveEggs([makeEggRecord()]);
  }

  // AC: SPEC-0007 AC-15
  it("saves the database limit with the kept backup limit and creates a database on a chosen host", async () => {
    signIn();
    const base = makeAdminServer();
    serveAdmin(
      makeAdminServer({
        server: { ...base.server, backup_limit: 3, database_limit: 2 },
        deletion: null,
      }),
    );
    serveHosts([makeDatabaseHost()]);
    const limits: unknown[] = [];
    const creates: unknown[] = [];
    network.use(
      onGet("/api/application/servers/{server_id}/databases", () =>
        json({ data: [makeDatabase()] }),
      ),
      onPatch("/api/application/servers/{server_id}/feature-limits", async ({ request }) => {
        const body = await request.json();
        limits.push(body);
        return json(body);
      }),
      onPost("/api/application/servers/{server_id}/databases", async ({ request }) => {
        creates.push(await request.json());
        return json(makeDatabase({ state: "creating" }), 202);
      }),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/databases`);
    const section = await screen.findByRole("region", { name: "Databases" });
    const limit = within(section).getByRole("spinbutton", { name: "Database limit" });
    await user.clear(limit);
    await user.type(limit, "101");
    await user.click(within(section).getByRole("button", { name: "Save the database limit" }));
    expect(within(section).getByText("Enter a whole number from 0 to 100.")).toBeInTheDocument();
    await user.clear(limit);
    await user.type(limit, "4");
    await user.click(within(section).getByRole("button", { name: "Save the database limit" }));
    await waitFor(() => expect(limits).toEqual([{ backup_limit: 3, database_limit: 4 }]));
    // Admins see the connection details but never a password.
    expect(
      await within(section).findByRole("rowheader", { name: "sq3h7k2mf_luckperms" }),
    ).toBeInTheDocument();
    expect(within(section).queryByRole("button", { name: /^Show password/ })).toBeNull();
    await user.click(within(section).getByRole("button", { name: "Create database" }));
    const dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("Name"), "stats");
    await user.click(within(dialog).getByRole("button", { name: "Create database" }));
    expect(within(dialog).getByText("Choose a database host.")).toBeInTheDocument();
    await user.selectOptions(
      within(dialog).getByLabelText("Database host"),
      "dbh_01jd0000000000000000000001",
    );
    await user.click(within(dialog).getByRole("button", { name: "Create database" }));
    await waitFor(() =>
      expect(creates).toEqual([
        {
          name: "stats",
          remote: "%",
          max_connections: 0,
          host_id: "dbh_01jd0000000000000000000001",
        },
      ]),
    );
  });
});

describe("review fixes (F2, F3, F5, F7)", () => {
  async function openEdit(host: DatabaseHost) {
    signIn();
    serveHosts([host]);
    const result = renderApp("/admin/database-hosts");
    await result.user.click(await screen.findByRole("button", { name: `Edit ${host.name}` }));
    const dialog = await screen.findByRole("dialog", { name: `Edit ${host.name}` });
    return { ...result, dialog };
  }

  // AC: SPEC-0007 AC-15
  it("F2: announces a panel field error after Save and focuses the field", async () => {
    let calls = 0;
    network.use(
      onPatch("/api/application/database-hosts/{host_id}", () => {
        calls += 1;
        return calls === 1
          ? problem("validation_failed", {
              errors: [{ pointer: "/host", code: "validation_failed" }],
            })
          : problem("container_access_protected");
      }),
    );
    const { user, dialog } = await openEdit(makeDatabaseHost({ database_count: 0 }));
    await user.click(within(dialog).getByRole("button", { name: "Save host" }));
    const host = within(dialog).getByLabelText("Host");
    await waitFor(() => expect(host).toHaveFocus());
    expect(host).toHaveAttribute("aria-invalid", "true");
    expect(host).toHaveAccessibleDescription(
      "Enter the host name or IP address the panel connects to.",
    );
    expect(within(dialog).getByRole("alert")).toHaveTextContent(
      "The panel did not accept the host. Check the marked fields.",
    );
    // container_access_protected lands on the container access group.
    await user.click(within(dialog).getByRole("button", { name: "Save host" }));
    const group = within(dialog).getByRole("group", { name: "Container access" });
    await waitFor(() => expect(group).toHaveFocus());
    expect(group).toHaveAccessibleDescription(/An entry points at a protected port/);
    expect(within(dialog).getByRole("alert")).toHaveTextContent("Check the marked fields.");
  });

  // AC: SPEC-0007 AC-15
  it("F3: saves a zero-capacity host unchanged and creates one with capacity zero", async () => {
    const bodies: unknown[] = [];
    network.use(
      onPatch("/api/application/database-hosts/{host_id}", async ({ request }) => {
        bodies.push(await request.json());
        return json(makeDatabaseHost({ max_databases: 0 }));
      }),
      onPost("/api/application/database-hosts", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        return json(makeDatabaseHost({ name: body.name }), 201);
      }),
    );
    const { user, dialog } = await openEdit(makeDatabaseHost({ max_databases: 0 }));
    expect(within(dialog).getByLabelText("Maximum databases (optional)")).toHaveValue(0);
    await user.click(within(dialog).getByRole("button", { name: "Save host" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toMatchObject({ max_databases: 0 });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    await user.click(screen.getByRole("button", { name: "Add host" }));
    const create = await screen.findByRole("dialog", { name: "Add a database host" });
    await user.type(within(create).getByLabelText("Name"), "Voll");
    await user.type(within(create).getByLabelText("Host"), "db.example.com");
    await user.type(within(create).getByLabelText("Admin user"), "root");
    await user.type(within(create).getByLabelText("Admin password"), ADMIN_PASSWORD);
    await user.type(within(create).getByLabelText("Maximum databases (optional)"), "0");
    await user.click(within(create).getByRole("button", { name: "Add host" }));
    await waitFor(() => expect(bodies).toHaveLength(2));
    expect(bodies[1]).toMatchObject({ name: "Voll", max_databases: 0 });
  });

  // AC: SPEC-0007 AC-15
  it("F5: a cleared address for game servers sends the host instead of keeping the old one", async () => {
    const bodies: Record<string, unknown>[] = [];
    network.use(
      onPatch("/api/application/database-hosts/{host_id}", async ({ request }) => {
        const body = await request.json();
        bodies.push(body as Record<string, unknown>);
        return json(makeDatabaseHost({ display_address: body.display_address ?? "stale" }));
      }),
    );
    const { user, dialog } = await openEdit(
      makeDatabaseHost({ host: "10.0.0.5", display_address: "db.public.example" }),
    );
    await user.clear(within(dialog).getByLabelText("Address for game servers (optional)"));
    await user.click(within(dialog).getByRole("button", { name: "Save host" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.display_address).toBe("10.0.0.5");
  });

  // AC: SPEC-0007 AC-15
  it("F7: offers hosts and nodes beyond the first page and recovers from a failed page", async () => {
    signIn();
    const base = makeAdminServer();
    network.use(
      onGet("/api/application/servers/{server_id}", () =>
        json(makeAdminServer({ server: { ...base.server, database_limit: 5 }, deletion: null })),
      ),
      clientServerFor(
        makeAdminServer({ server: { ...base.server, database_limit: 5 }, deletion: null }),
      ),
      onGet("/api/application/nodes/{node_id}/allocations", () =>
        json({ data: [], next_cursor: null }),
      ),
      onGet("/api/application/servers/{server_id}/databases", () => json({ data: [] })),
    );
    serveEggs([makeEggRecord()]);
    let failSecond = true;
    network.use(
      onGet("/api/application/database-hosts", ({ request }) => {
        const cursor = new URL(request.url).searchParams.get("cursor");
        if (cursor === null) return json({ data: [makeDatabaseHost()], next_cursor: "2" });
        if (failSecond) return problem("internal");
        return json({
          data: [makeDatabaseHost({ id: "dbh_01jd0000000000000000000077", name: "Seite zwei" })],
          next_cursor: null,
        });
      }),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/databases`);
    const section = await screen.findByRole("region", { name: "Databases" });
    expect(
      await within(section).findByText(/Not every database host could be loaded/),
    ).toBeInTheDocument();
    failSecond = false;
    await user.click(within(section).getByRole("button", { name: "Load the hosts again" }));
    await waitFor(() => expect(within(section).queryByText(/Not every database host/)).toBeNull());
    await user.click(within(section).getByRole("button", { name: "Create database" }));
    const dialog = await screen.findByRole("dialog");
    expect(
      within(within(dialog).getByLabelText("Database host")).getByRole("option", {
        name: /^Seite zwei/,
      }),
    ).toBeInTheDocument();
  });

  // AC: SPEC-0007 AC-15
  it("F7: binds a node from the second node page", async () => {
    signIn();
    network.use(
      onGet("/api/application/database-hosts", () => json({ data: [], next_cursor: null })),
      onGet("/api/application/nodes", ({ request }) =>
        new URL(request.url).searchParams.get("cursor") === null
          ? json({ data: [makeNode()], next_cursor: "p2" })
          : json({
              data: [
                makeNode({ id: "node_01jd0000000000000000000099", name: "Knoten auf Seite zwei" }),
              ],
              next_cursor: null,
            }),
      ),
    );
    const { user } = renderApp("/admin/database-hosts");
    await user.click(await screen.findByRole("button", { name: "Add host" }));
    const dialog = await screen.findByRole("dialog");
    expect(await within(dialog).findByLabelText("Knoten auf Seite zwei")).toBeInTheDocument();
  });
});
