// A role that may only look (S-01): the page opens with everything the panel
// delivers for the `*.read` key and offers no change the panel would refuse.
import { permissions } from "@halvo/permissions";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import type { AdminGrants } from "@/lib/admin-grants";
import { makeBackupTarget } from "@/mocks/backup-fixtures";
import { makeAdminServerListItem, makeUser } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { makeDatabaseHost, makeOrphan } from "@/mocks/schedule-db-fixtures";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

function signInWith(...permissions: string[]) {
  const grants: AdminGrants["grants"] = permissions.map((permission) => ({
    permission,
    scope: { all: true, node_ids: [] },
  }));
  signIn(makeUser({ id: "usr_01jd0000000000000000000007", root_admin: false }), grants);
}

const main = () => within(screen.getByRole("main"));

/** Every administration request of the page: a role must not cause a refused one. */
function recordRequests(): Set<string> {
  const paths = new Set<string>();
  network.events.on("request:start", ({ request }) => {
    const { pathname } = new URL(request.url);
    if (pathname.startsWith("/api/application/")) paths.add(pathname);
  });
  return paths;
}

afterEach(() => network.events.removeAllListeners());

async function navEntry(name: string): Promise<string | null> {
  const nav = (await screen.findAllByRole("navigation", { name: "Main" }))[0];
  if (nav === undefined) throw new Error("no main navigation");
  await within(nav).findByRole("link", { name: "Servers" });
  for (const group of within(nav).queryAllByRole("button", { expanded: false })) {
    fireEvent.click(group);
  }
  return within(nav).queryByRole("link", { name })?.getAttribute("href") ?? null;
}

const CHANGES = /add|edit|more actions|retry|forget/i;

describe("backup targets by role", () => {
  const target = makeBackupTarget();

  it.each([
    ["read only", "admin.backup_targets.read", false],
    ["manage", "admin.backup_targets.manage", true],
  ])("%s", async (_name, permission, changes) => {
    signInWith("admin.backup_targets.read", permission);
    network.use(
      onGet("/api/application/backup-targets", () => json({ data: [target], next_cursor: null })),
    );
    const requests = recordRequests();
    renderApp("/admin/backups/targets");
    expect(await screen.findByRole("button", { name: `Details of ${target.name}` })).toBeVisible();
    expect(main().queryAllByRole("button", { name: CHANGES }).length > 0).toBe(changes);
    // The only section this role may read, and the entry leads to it.
    const sections = within(main().getByRole("navigation", { name: "Backup sections" }));
    expect(sections.getAllByRole("link").map((link) => link.textContent)).toEqual(["Targets"]);
    expect(await navEntry("Backups")).toBe("/admin/backups/targets");
    expect([...requests]).toEqual(["/api/application/backup-targets"]);
  });

  it("neither", async () => {
    signInWith("admin.audit.read");
    const requests = recordRequests();
    renderApp("/admin/backups/targets");
    await screen.findByText("You do not have permission to see backup targets.");
    expect(await navEntry("Backups")).toBeNull();
    expect([...requests]).toEqual([]);
  });

  it("leads to the backups themselves where the role may read them", async () => {
    signInWith("admin.backups.read", "admin.backup_targets.read");
    renderApp("/admin/backups/targets");
    await screen.findByRole("heading", { level: 1, name: "Backup targets" });
    await waitFor(async () => expect(await navEntry("Backups")).toBe("/admin/backups"));
  });
});

describe("database hosts by role", () => {
  const host = makeDatabaseHost();
  const orphan = makeOrphan();

  it.each([
    ["read only", "admin.database_hosts.read", false],
    ["manage", "admin.database_hosts.manage", true],
  ])("%s", async (_name, permission, changes) => {
    signInWith("admin.database_hosts.read", permission);
    network.use(
      onGet("/api/application/database-hosts", () => json({ data: [host], next_cursor: null })),
      onGet("/api/application/databases/orphaned", () =>
        json({ data: [orphan], next_cursor: null }),
      ),
    );
    const requests = recordRequests();
    const { user } = renderApp("/admin/database-hosts");
    expect(await screen.findByRole("button", { name: `Details of ${host.name}` })).toBeVisible();
    expect(main().queryAllByRole("button", { name: CHANGES }).length > 0).toBe(changes);
    expect(await navEntry("Databases")).toBe("/admin/database-hosts");

    await user.click(main().getByRole("link", { name: "Orphaned databases" }));
    expect(await screen.findByRole("heading", { name: orphan.schema })).toBeVisible();
    expect(main().queryAllByRole("button", { name: CHANGES }).length > 0).toBe(changes);
    expect([...requests].sort()).toEqual([
      "/api/application/database-hosts",
      "/api/application/databases/orphaned",
    ]);
  });

  it.each(["/admin/database-hosts", "/admin/database-hosts/orphaned"])(
    "neither: %s",
    async (path) => {
      signInWith("admin.audit.read");
      const requests = recordRequests();
      renderApp(path);
      await screen.findByText("You do not have permission to see database hosts.");
      expect(await navEntry("Databases")).toBeNull();
      expect([...requests]).toEqual([]);
    },
  );
});

describe("names a role may not read", () => {
  it("says why nodes and owners have no name in the list of all servers", async () => {
    signInWith("admin.servers.read");
    network.use(
      onGet("/api/application/servers", () =>
        json({ data: [makeAdminServerListItem()], next_cursor: null }),
      ),
    );
    renderApp("/admin/servers");
    await waitFor(() =>
      expect(main().getAllByText("No permission to see nodes").length).toBeGreaterThan(0),
    );
    expect(main().getAllByText("No permission to see users").length).toBeGreaterThan(0);
    expect(main().queryByText("Unknown node")).toBeNull();
    expect(main().queryByText("Unknown owner")).toBeNull();
  });

  it("shows the permissions of a role in words", async () => {
    signInWith("admin.roles.read");
    network.use(
      onGet("/api/application/roles/{role_id}", () =>
        json({
          id: "rol_01jd0000000000000000000001",
          name: "Support",
          description: "",
          permissions: ["admin.health.read", "admin.newer.key"],
          nodes: { all: true, node_ids: [] },
          user_count: 0,
          created_at: "2026-11-23T09:00:00Z",
          updated_at: "2026-11-23T09:00:00Z",
        }),
      ),
    );
    renderApp("/admin/roles/rol_01jd0000000000000000000001");
    expect(await screen.findByText(permissions["admin.health.read"].descriptionEn)).toBeVisible();
    expect(screen.queryByText("admin.health.read")).toBeNull();
    // A key of a newer panel has no words here.
    expect(screen.getByText("admin.newer.key")).toBeVisible();
  });
});
