// SPEC-0010 D53 (TASK-0179 AC-04): the navigation and the admin actions
// follow the caller's effective admin grants; a 403 fetches them once more;
// the grants are cached per user and dropped on sign-out. The UI only hides;
// the panel decides every request (S-01).
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { AdminGrants } from "@/lib/admin-grants";
import type { Schemas } from "@/lib/api";
import { makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const NODE_A = "node_01jd0000000000000000000001";
const holder = makeUser({ id: "usr_01jd0000000000000000000007", root_admin: false });

function grant(permission: string, nodeIds: string[] | null): AdminGrants["grants"][number] {
  return { permission, scope: { all: nodeIds === null, node_ids: nodeIds ?? [] } };
}

function makeAdminUser(): Schemas["AdminUser"] {
  return {
    id: "usr_01jd0000000000000000000002",
    username: "player",
    email: "player@example.com",
    email_verified: true,
    root_admin: false,
    suspended: false,
    suspended_at: null,
    setup_pending: false,
    has_password: true,
    mfa_enabled: true,
    roles: [],
    created_at: "2026-11-23T09:00:00Z",
  };
}

async function navLinks(): Promise<string[]> {
  const nav = (await screen.findAllByRole("navigation", { name: "Main" }))[0];
  if (nav === undefined) throw new Error("no main navigation");
  await within(nav).findByRole("link", { name: "Servers" });
  // TASK-0253: the admin pages sit in groups that start closed; open them all,
  // so a missing entry means "not permitted", not "folded away".
  for (const group of within(nav).queryAllByRole("button", { expanded: false })) {
    fireEvent.click(group);
  }
  return within(nav)
    .getAllByRole("link")
    .map((link) => link.textContent?.trim() ?? "");
}

describe("admin grants drive the navigation (D53)", () => {
  it("shows a node-restricted admin exactly the server section", async () => {
    signIn(holder, [
      grant("admin.servers.read", [NODE_A]),
      grant("admin.servers.suspend", [NODE_A]),
    ]);
    network.use(onGet("/api/application/servers", () => json({ data: [], next_cursor: null })));
    renderApp("/admin/servers");
    await waitFor(async () => expect(await navLinks()).toContain("All servers"));
    const links = await navLinks();
    for (const hidden of ["Users", "Roles", "Settings", "Nodes", "Eggs", "Audit log"]) {
      expect(links).not.toContain(hidden);
    }
  });

  it("shows a settings-only admin the settings but not the users", async () => {
    signIn(holder, [grant("admin.settings.read", null)]);
    renderApp("/servers");
    await waitFor(async () => expect(await navLinks()).toContain("Settings"));
    expect(await navLinks()).not.toContain("Users");
  });

  it("shows a role holder without grants no admin section", async () => {
    signIn(holder, []);
    renderApp("/servers");
    const links = await navLinks();
    expect(links.filter((name) => !["Dashboard", "Servers"].includes(name))).toEqual([]);
  });
});

describe("admin grants drive the actions (D53)", () => {
  it("offers no user changes to a holder of admin.users.read only", async () => {
    signIn(holder, [grant("admin.users.read", null)]);
    network.use(
      onGet("/api/application/users/{user_id}", () => json(makeAdminUser())),
      onGet("/api/application/roles", () => json({ data: [], next_cursor: null })),
    );
    renderApp("/admin/users/usr_01jd0000000000000000000002");
    expect(await screen.findByText("You can view this user but not change them.")).toBeVisible();
    for (const name of ["Suspend user", "Reset second factors", "Delete user", "Save roles"]) {
      expect(screen.queryByRole("button", { name })).toBeNull();
    }
  });

  it("offers the user actions to a holder of admin.users.manage", async () => {
    signIn(holder, [grant("admin.users.manage", null), grant("admin.users.read", null)]);
    network.use(
      onGet("/api/application/users/{user_id}", () => json(makeAdminUser())),
      onGet("/api/application/roles", () => json({ data: [], next_cursor: null })),
    );
    renderApp("/admin/users/usr_01jd0000000000000000000002");
    expect(await screen.findByRole("button", { name: "Suspend user" })).toBeVisible();
    expect(screen.getByRole("button", { name: "Reset second factors" })).toBeVisible();
    expect(screen.getByRole("button", { name: "Delete user" })).toBeVisible();
  });
});

describe("the grants query (D53)", () => {
  it("is keyed by the user and fetched once more after a 403, not in a loop", async () => {
    signIn(holder, [grant("admin.users.read", null)]);
    let fetched = 0;
    let refuse = () => {};
    const refused = new Promise<void>((resolve) => {
      refuse = resolve;
    });
    network.use(
      onGet("/api/client/account/admin-grants", async () => {
        fetched += 1;
        // Keep the initial grants fetch in flight until the admin call refuses.
        // A 403 must trigger a fresh fetch even in this ordering.
        if (fetched === 1) await refused;
        return json({ root: false, grants: [grant("admin.users.read", null)], auth_version: 3 });
      }),
      onGet("/api/application/users", () => {
        refuse();
        return problem("forbidden");
      }),
    );
    const { queryClient } = renderApp("/admin/users");
    expect(
      await screen.findByText("You do not have permission to see the users."),
    ).toBeInTheDocument();
    await waitFor(() => expect(fetched).toBe(2));
    expect(queryClient.getQueryData(["admin-grants", holder.id])).toMatchObject({
      auth_version: 3,
    });
    expect(queryClient.getQueryData(["admin-grants", "usr_01jd0000000000000000000001"])).toBe(
      undefined,
    );
    // No further refetch without a further 403.
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(fetched).toBe(2);
  });

  it("is dropped on sign-out", async () => {
    signIn(holder, [grant("admin.settings.read", null)]);
    network.use(onPost("/api/client/auth/logout", () => new Response(null, { status: 204 })));
    const { queryClient, user } = renderApp("/servers");
    await waitFor(() =>
      expect(queryClient.getQueryData(["admin-grants", holder.id])).toBeDefined(),
    );
    await user.click(
      (await screen.findAllByRole("button", { name: /^User menu/ }))[0] as HTMLElement,
    );
    await user.click(await screen.findByRole("menuitem", { name: "Sign out" }));
    await waitFor(() =>
      expect(queryClient.getQueryData(["admin-grants", holder.id])).toBeUndefined(),
    );
  });
});
