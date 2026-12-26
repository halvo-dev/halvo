// SPEC-0010 AC-06 (TASK-0095), T-B07: the role editor, the users admin, the
// health page and badge, the logs viewer, the dashboard and the branding
// upload against the frozen contract (typed MSW handlers), including the
// panel's refusals (403, 409, 429, sudo) and one text per error code.
import { operationErrors } from "@halvo/api-client";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { brandingProblem, uploadBranding } from "@/features/admin-settings/branding-section";
import type { Schemas } from "@/lib/api";
import { activateLocale, i18n } from "@/lib/i18n";
import { problemMessage } from "@/lib/problem-messages";
import { makeNode, makeUser } from "@/mocks/fixtures";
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
import { renderApp, signIn } from "@/test/app";
import { makeAuthState, makeMfaStatus, serveAuthState, serveSudo } from "@/test/auth";
import { server as network } from "@/test/msw";

/** TASK-0298: the role editor names a box by its description; the key is its row's data. */
function permissionBox(key: string): HTMLInputElement {
  const box = document.querySelector<HTMLInputElement>(
    `[data-permission="${key}"] input[type=checkbox]`,
  );
  if (box === null) throw new Error(`No permission box for ${key}`);
  return box;
}

type Role = Schemas["Role"];
type AdminUser = Schemas["AdminUser"];

const HOSTILE = '<img src=x onerror="alert(1)">';

function makeRole(overrides: Partial<Role> = {}): Role {
  return {
    id: "rol_01jd0000000000000000000001",
    name: "Support",
    description: "",
    permissions: ["admin.servers.suspend"],
    nodes: { all: true, node_ids: [] },
    user_count: 0,
    created_at: "2026-11-24T10:00:00Z",
    ...overrides,
  };
}

function makeAdminUser(overrides: Partial<AdminUser> = {}): AdminUser {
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
    ...overrides,
  };
}

function serveNodes() {
  network.use(
    onGet("/api/application/nodes", () =>
      json({
        data: [makeNode(), makeNode({ id: "node_01jd0000000000000000000002", name: "node-2" })],
        next_cursor: null,
      }),
    ),
  );
}

function serveSudoDialog() {
  serveAuthState(makeAuthState());
  network.use(
    onGet("/api/client/account/mfa", () => json(makeMfaStatus())),
    onGet("/api/client/account/identities", () => json({ data: [] })),
    onPost("/api/client/auth/sudo", () => {
      serveSudo();
      return json({ sudo_until: new Date(Date.now() + 900_000).toISOString() });
    }),
  );
}

async function confirmSudo(user: ReturnType<typeof renderApp>["user"]) {
  const dialog = await screen.findByRole("dialog", { name: "Confirm it is you" });
  await user.type(
    await within(dialog).findByLabelText("Password", { selector: "input[type=password]" }),
    "pw",
  );
  await user.click(within(dialog).getByRole("button", { name: "Confirm" }));
}

describe("error messages", () => {
  // AC: SPEC-0010 AC-06
  it("has its own text for every error code of the SPEC-0010 operations the pages call", () => {
    activateLocale("en");
    const missing: string[] = [];
    for (const operation of [
      "listRoles",
      "createRole",
      "getRole",
      "updateRole",
      "deleteRole",
      "listUsers",
      "createAdminUser",
      "getAdminUser",
      "updateAdminUser",
      "deleteAdminUser",
      "resetAdminUserMfa",
      "setAdminUserRoot",
      "resendAdminAccountSetup",
      "getAdminHealth",
      "refreshAdminHealth",
      "rotateHealthToken",
      "listPanelLogs",
      "getPanelLogPage",
      "deletePanelLog",
      "getAdminDashboard",
      "getClientDashboard",
      "uploadBrandingAsset",
      "deleteBrandingAsset",
    ]) {
      const codes = operationErrors[operation];
      expect(codes, operation).toBeDefined();
      for (const code of codes ?? []) {
        if (problemMessage(i18n, code) === code) missing.push(`${operation}: ${code}`);
      }
    }
    expect(missing).toEqual([]);
  });
});

describe("/admin/roles (D1, D4, D5, D30, D52)", () => {
  // AC: SPEC-0010 AC-06
  it("lists roles as text, with scope and holders, and an empty state", async () => {
    signIn();
    network.use(
      onGet("/api/application/roles", () =>
        json({
          data: [
            makeRole({ name: HOSTILE, user_count: 3 }),
            makeRole({
              id: "rol_01jd0000000000000000000002",
              name: "Frankfurt",
              nodes: { all: false, node_ids: ["node_01jd0000000000000000000001"] },
            }),
          ],
          next_cursor: null,
        }),
      ),
    );
    renderApp("/admin/roles");
    const list = await screen.findByRole("table", { name: "Roles" });
    expect(within(list).getByRole("link", { name: HOSTILE })).toBeInTheDocument();
    expect(document.querySelector("img")).toBeNull();
    // The scope has its own column; on phones the same badge stands under the name instead.
    const scoped = within(list).getByRole("link", { name: "Frankfurt" }).closest("tr");
    expect(scoped?.querySelectorAll("td")[1]).toHaveTextContent("1 node");
    expect(scoped?.querySelectorAll("td")[1]).toBeVisible();
    const row = within(list).getByRole("link", { name: HOSTILE }).closest("tr");
    expect(row?.querySelectorAll("td")[3]).toHaveTextContent("3");
  });

  // AC: SPEC-0010 AC-06
  it("says when there is no role and when the session may not see roles", async () => {
    signIn();
    network.use(onGet("/api/application/roles", () => json({ data: [], next_cursor: null })));
    const first = renderApp("/admin/roles");
    expect(await screen.findByText(/No role exists yet/)).toBeVisible();
    first.unmount();
    network.use(onGet("/api/application/roles", () => problem("forbidden")));
    renderApp("/admin/roles");
    expect(await screen.findByText("You do not have permission to see the roles.")).toBeVisible();
    expect(screen.queryByRole("link", { name: "New role" })).toBeNull();
  });

  // AC: SPEC-0010 AC-06
  it("shows implied keys, stores only the stronger key and limits node-independent keys", async () => {
    signIn();
    serveNodes();
    const bodies: RequestBody<"/api/application/roles", "post">[] = [];
    network.use(
      onPost("/api/application/roles", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        return json(
          makeRole({
            id: "rol_01jd0000000000000000000009",
            ...body,
            nodes: body.nodes ?? { all: true, node_ids: [] },
          }),
          201,
        );
      }),
      onGet("/api/application/roles/{role_id}", () => json(makeRole())),
      onGet("/api/application/roles", () => json({ data: [], next_cursor: null })),
    );
    const { user } = renderApp("/admin/roles/new");
    await user.type(await screen.findByLabelText("Name"), "Ops");
    const suspend = permissionBox("admin.servers.suspend");
    await user.click(suspend);
    const read = permissionBox("admin.servers.read");
    expect(read).toBeChecked();
    expect(read).toHaveAttribute("aria-disabled", "true");
    expect(read).toHaveAccessibleDescription(/Included in:/);
    // P-12 (TASK-0298): see and change side by side per area; keys only in the disclosure.
    const servers = document.querySelector('[data-group] [data-permission="admin.servers.read"]');
    expect(servers?.closest("[data-column]")).toHaveAttribute("data-column", "see");
    expect(suspend.closest("[data-column]")).toHaveAttribute("data-column", "change");
    expect(read).not.toHaveAccessibleName(/admin\.servers\.read/);
    const technical = document.querySelector("[data-technical-keys]");
    expect(technical).toHaveTextContent("admin.servers.suspend");
    // A user management key brings the D52 hint.
    expect(document.querySelector("[data-hint=dominance]")).toBeNull();
    await user.click(permissionBox("admin.users.manage"));
    expect(document.querySelector("[data-hint=dominance]")).toHaveTextContent(/Server owners/);
    // Restricting to nodes: node-independent keys cannot be added, chosen ones block saving.
    await user.click(screen.getByRole("radio", { name: "Only the chosen nodes" }));
    await user.click(await screen.findByRole("checkbox", { name: "node-1" }));
    const eggs = permissionBox("admin.eggs.read");
    expect(eggs).toHaveAttribute("aria-disabled", "true");
    await user.click(eggs);
    expect(eggs).not.toBeChecked();
    await user.click(screen.getByRole("button", { name: "Create role" }));
    expect(await screen.findByText(/exist only on all nodes. Remove them/)).toBeVisible();
    expect(bodies).toEqual([]);
    await user.click(permissionBox("admin.users.manage"));
    await user.click(screen.getByRole("button", { name: "Create role" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({
      name: "Ops",
      permissions: ["admin.servers.suspend"],
      nodes: { all: false, node_ids: ["node_01jd0000000000000000000001"] },
    });
  });

  // AC: SPEC-0010 AC-06
  it("shows the grant rule, dominance and in-use refusals of the panel", async () => {
    signIn();
    serveNodes();
    let answer: "role_permission_not_held" | "target_not_dominated" = "role_permission_not_held";
    network.use(
      onGet("/api/application/roles/{role_id}", () => json(makeRole({ user_count: 2 }))),
      onPatch("/api/application/roles/{role_id}", () => problem(answer)),
      onDelete("/api/application/roles/{role_id}", () => problem("role_in_use")),
    );
    const { user } = renderApp("/admin/roles/rol_01jd0000000000000000000001");
    expect(await screen.findByText(/2 users hold this role/)).toBeVisible();
    await user.click(permissionBox("admin.health.read"));
    await user.click(screen.getByRole("button", { name: "Save role" }));
    expect(await screen.findByText(/only grant permissions that you hold yourself/)).toBeVisible();
    answer = "target_not_dominated";
    await user.click(screen.getByRole("button", { name: "Save role" }));
    expect(
      await screen.findByText(/A holder of this role has rights that you do not hold/),
    ).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Delete role" }));
    const dialog = await screen.findByRole("alertdialog");
    // The panel would refuse: the dialog says why and does not offer it.
    expect(dialog).toHaveAccessibleDescription(/2 users still have the role/);
    expect(within(dialog).getByRole("button", { name: "Delete role" })).toBeDisabled();
  });

  // Task: TASK-0640
  it("says what a save does and what became of it beside the button", async () => {
    signIn();
    serveNodes();
    let role = makeRole({ user_count: 2 });
    network.use(
      onGet("/api/application/roles/{role_id}", () => json(role)),
      onPatch("/api/application/roles/{role_id}", async ({ request }) => {
        const body = await request.json();
        role = makeRole({ user_count: 2, name: body.name ?? role.name });
        return json(role);
      }),
    );
    const { user } = renderApp("/admin/roles/rol_01jd0000000000000000000001");
    const save = await screen.findByRole("button", { name: "Save role" });
    const row = save.closest<HTMLElement>("[data-save-row]");
    expect(row).not.toHaveTextContent("Unsaved changes");
    const name = screen.getByRole("textbox", { name: "Name" });
    await user.clear(name);
    await user.type(name, "Night shift");
    expect(row).toHaveTextContent("Unsaved changes");
    // Only other permissions or nodes end the sessions of the role's users.
    expect(row).not.toHaveTextContent("signs the role's users out");
    await user.click(permissionBox("admin.health.read"));
    expect(row).toHaveTextContent("Saving signs the role's users out.");
    await user.click(permissionBox("admin.health.read"));
    expect(row).not.toHaveTextContent("signs the role's users out");
    await user.click(save);
    await waitFor(() => expect(row).toHaveTextContent("The role “Night shift” was saved."));
    expect(row).not.toHaveTextContent("Unsaved changes");
  });

  // AC: SPEC-0010 AC-06
  it("shows the refusal when a role came into use in the meantime", async () => {
    signIn();
    serveNodes();
    network.use(
      onGet("/api/application/roles/{role_id}", () => json(makeRole({ user_count: 0 }))),
      onDelete("/api/application/roles/{role_id}", () => problem("role_in_use")),
    );
    const { user } = renderApp("/admin/roles/rol_01jd0000000000000000000001");
    await user.click(await screen.findByRole("button", { name: "Delete role" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete role" }));
    expect(
      await within(dialog).findByText(
        "The role is still assigned to users. Remove it from them first.",
      ),
    ).toBeVisible();
  });
});

describe("/admin/users (D8, D9, D25, D26, D40)", () => {
  it("offers to reset the filters where a search finds nobody", async () => {
    signIn();
    const queries: string[] = [];
    network.use(
      onGet("/api/application/roles", () => json({ data: [makeRole()], next_cursor: null })),
      onGet("/api/application/users", ({ request }) => {
        queries.push(new URL(request.url).search);
        return json({ data: [], next_cursor: null });
      }),
    );
    const { user } = renderApp("/admin/users?q=nobody&status=suspended");
    expect(await screen.findByText("No user matches these filters.")).toBeVisible();
    expect(queries.at(-1)).toContain("nobody");
    // One way back, at the place where the result is missing.
    await user.click(screen.getByRole("button", { name: "Reset filters" }));
    expect(await screen.findByText("There are no users yet.")).toBeVisible();
    expect(queries.at(-1)).not.toContain("nobody");
    expect(screen.queryByRole("button", { name: "Reset filters" })).not.toBeInTheDocument();
  });

  // AC: SPEC-0010 AC-06
  it("searches from 2 characters on and sends the filters", async () => {
    signIn();
    const queries: string[] = [];
    network.use(
      onGet("/api/application/roles", () => json({ data: [makeRole()], next_cursor: null })),
      onGet("/api/application/users", ({ request }) => {
        queries.push(new URL(request.url).search);
        return json({
          data: [
            {
              id: "usr_01jd0000000000000000000002",
              username: "player",
              email: "player@example.com",
              root_admin: false,
              setup_pending: false,
              created_at: "2026-11-23T09:00:00Z",
              suspended: true,
              roles: [{ id: "rol_01jd0000000000000000000001", name: HOSTILE }],
            },
          ],
          next_cursor: null,
        });
      }),
    );
    const { user, router } = renderApp("/admin/users");
    const list = await screen.findByRole("table", { name: "Users" });
    expect(within(list).getByText("Suspended")).toBeVisible();
    expect(within(list).getByText(`Roles: ${HOSTILE}`)).toBeVisible();
    // Task: TASK-0314 AC-03 (text search applies on Enter, like every search)
    await user.type(screen.getByLabelText("Username or email starts with"), "p{Enter}");
    expect(screen.getByText("Enter at least 2 characters to search.")).toBeVisible();
    await user.type(screen.getByLabelText("Username or email starts with"), "l{Enter}");
    await user.selectOptions(screen.getByLabelText("Status"), "suspended");
    await user.selectOptions(screen.getByLabelText("Role"), "rol_01jd0000000000000000000001");
    await waitFor(() =>
      expect(queries.at(-1)).toBe(
        "?query=pl&suspended=true&role_id=rol_01jd0000000000000000000001&limit=50",
      ),
    );
    expect(queries.some((query) => query.includes("query=p&"))).toBe(false);
    // Task: TASK-0314 AC-03 (list filters live in the URL)
    expect(router.state.location.search).toEqual({
      q: "pl",
      status: "suspended",
      role: "rol_01jd0000000000000000000001",
    });
  });

  // AC: SPEC-0010 AC-06
  it("offers root changes only to a root admin and asks for sudo (D25)", async () => {
    signIn();
    serveSudoDialog();
    network.use(
      onGet("/api/application/users/{user_id}", () => json(makeAdminUser())),
      onGet("/api/application/roles", () => json({ data: [], next_cursor: null })),
    );
    let calls = 0;
    network.use(
      onPut("/api/application/users/{user_id}/root", async ({ request }) => {
        calls += 1;
        if (calls === 1) return problem("sudo_required");
        const body = await request.json();
        return json(makeAdminUser({ root_admin: body.root_admin }));
      }),
    );
    const { user } = renderApp("/admin/users/usr_01jd0000000000000000000002");
    await user.click(await screen.findByRole("button", { name: "Make root admin" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Make root admin" }));
    await confirmSudo(user);
    expect(await screen.findByText("player is now a root admin.")).toBeInTheDocument();
    expect(calls).toBe(2);
  });

  // AC: SPEC-0010 AC-06
  it("offers no change of a root admin to an admin who is not root (D25)", async () => {
    signIn(makeUser({ root_admin: false }), [
      { permission: "admin.users.read", scope: { all: true, node_ids: [] } },
      { permission: "admin.users.manage", scope: { all: true, node_ids: [] } },
    ]);
    network.use(
      onGet("/api/application/users/{user_id}", ({ params }) =>
        json(
          params.user_id === "usr_01jd0000000000000000000003"
            ? makeAdminUser({ id: params.user_id, username: "chefin", root_admin: true })
            : makeAdminUser(),
        ),
      ),
      onGet("/api/application/roles", () => problem("forbidden")),
    );
    const { unmount } = renderApp("/admin/users/usr_01jd0000000000000000000003");
    expect(
      await screen.findByText(
        "This user is a root admin. Only root admins can change root admins.",
      ),
    ).toBeVisible();
    expect(screen.getByRole("region", { name: "Overview" })).toBeVisible();
    for (const name of ["Suspend user", "Delete user", "Reset second factors", "Save account"]) {
      expect(screen.queryByRole("button", { name })).toBeNull();
    }
    unmount();
    renderApp("/admin/users/usr_01jd0000000000000000000002");
    expect(await screen.findByText("Only root admins can make a user root admin.")).toBeVisible();
    expect(screen.queryByRole("button", { name: /root admin/ })).toBeNull();
    expect(
      await screen.findByText("You cannot see the roles, so you cannot assign any."),
    ).toBeVisible();
  });

  // AC: SPEC-0010 AC-06
  it("suspends, shows dominance and last-root refusals, and resends the setup mail", async () => {
    signIn();
    const patches: RequestBody<"/api/application/users/{user_id}", "patch">[] = [];
    let suspendAnswer: "ok" | "target_not_dominated" | "last_root_admin" = "target_not_dominated";
    network.use(
      onGet("/api/application/users/{user_id}", () =>
        json(makeAdminUser({ setup_pending: true, has_password: false })),
      ),
      onGet("/api/application/roles", () => json({ data: [], next_cursor: null })),
      onPatch("/api/application/users/{user_id}", async ({ request }) => {
        const body = await request.json();
        patches.push(body);
        if (suspendAnswer !== "ok") return problem(suspendAnswer);
        return json(
          makeAdminUser({
            suspended: true,
            suspended_at: "2026-11-25T08:00:00Z",
            setup_pending: true,
            has_password: false,
          }),
        );
      }),
      onPost("/api/application/users/{user_id}/account-setup/resend", () => json({}, 202)),
    );
    const { user } = renderApp("/admin/users/usr_01jd0000000000000000000002");
    await user.click(await screen.findByRole("button", { name: "Suspend user" }));
    let dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Suspend user" }));
    expect(await within(dialog).findByText(/has rights that you do not hold/)).toBeVisible();
    suspendAnswer = "last_root_admin";
    await user.click(within(dialog).getByRole("button", { name: "Suspend user" }));
    expect(await within(dialog).findByText(/last active root admin/)).toBeVisible();
    suspendAnswer = "ok";
    await user.click(within(dialog).getByRole("button", { name: "Suspend user" }));
    expect(await screen.findByText("player is suspended.")).toBeInTheDocument();
    expect(patches.at(-1)).toEqual({ suspended: true });
    expect(await screen.findByRole("button", { name: "Lift suspension" })).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Resend the setup mail" }));
    expect(
      await screen.findByText("A new account setup mail was sent to player@example.com."),
    ).toBeInTheDocument();
    dialog = screen.queryByRole("alertdialog") as HTMLElement;
    expect(dialog).toBeNull();
  });

  // AC: SPEC-0010 AC-06
  it("resets second factors after the sudo dialog and never shows the own account's actions", async () => {
    signIn();
    serveSudoDialog();
    let resets = 0;
    network.use(
      onGet("/api/application/users/{user_id}", ({ params }) =>
        json(
          params.user_id === "usr_01jd0000000000000000000001"
            ? makeAdminUser({ id: params.user_id, username: "admin", root_admin: true })
            : makeAdminUser(),
        ),
      ),
      onGet("/api/application/roles", () => json({ data: [], next_cursor: null })),
      onPost("/api/application/users/{user_id}/mfa/reset", () => {
        resets += 1;
        return resets === 1 ? problem("sudo_required") : new Response(null, { status: 204 });
      }),
    );
    const { user, unmount } = renderApp("/admin/users/usr_01jd0000000000000000000002");
    await user.click(await screen.findByRole("button", { name: "Reset second factors" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Reset second factors" }));
    await confirmSudo(user);
    expect(
      await screen.findByText("The second factors of player were removed."),
    ).toBeInTheDocument();
    expect(resets).toBe(2);
    unmount();
    renderApp("/admin/users/usr_01jd0000000000000000000001");
    expect(await screen.findByText(/This is your own account/)).toBeVisible();
    expect(screen.queryByRole("button", { name: "Suspend user" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Delete user" })).toBeNull();
  });

  // AC: SPEC-0010 AC-06
  it("creates a user with the setup mail and maps a conflict to the username", async () => {
    signIn();
    const bodies: RequestBody<"/api/application/users", "post">[] = [];
    network.use(
      onGet("/api/application/roles", () => json({ data: [makeRole()], next_cursor: null })),
      onPost("/api/application/users", async ({ request }) => {
        bodies.push(await request.json());
        return problem("conflict");
      }),
    );
    const { user } = renderApp("/admin/users/new");
    await user.type(await screen.findByLabelText("Username"), "neu.nutzer");
    await user.type(screen.getByLabelText("Email address"), "neu@example.com");
    await user.click(await screen.findByRole("checkbox", { name: /Support/ }));
    await user.click(screen.getByRole("button", { name: "Create user" }));
    expect(await screen.findByText(/already used by another account/)).toBeVisible();
    expect(screen.getByLabelText("Username")).toHaveFocus();
    expect(bodies).toEqual([
      {
        username: "neu.nutzer",
        email: "neu@example.com",
        role_ids: ["rol_01jd0000000000000000000001"],
      },
    ]);
  });
});

describe("/admin dashboard (D14, D31)", () => {
  // AC: SPEC-0010 AC-06
  it("renders only the widgets the panel returns", async () => {
    signIn(makeUser({ root_admin: false }));
    network.use(
      onGet("/api/application/dashboard", () =>
        json({
          panel_version: "1.0.0",
          help_links: [
            { label_key: "dashboard.help.documentation", url: "https://halvo.example.org/docs" },
            { label_key: "dashboard.help.evil", url: "javascript:alert(1)" },
          ],
          servers: {
            total: 3,
            running: 2,
            starting: 0,
            stopping: 0,
            offline: 1,
            unknown: 0,
            installing: 0,
            suspended: 0,
          },
        }),
      ),
    );
    renderApp("/admin");
    const servers = await screen.findByRole("region", { name: "Servers" });
    expect(within(servers).getByText("3")).toBeVisible();
    for (const absent of ["Nodes", "Users", "Health"]) {
      expect(screen.queryByRole("region", { name: absent })).toBeNull();
    }
    expect(screen.queryByText(/Finish the setup/)).toBeNull();
    expect(screen.getByRole("link", { name: /Documentation/ })).toHaveAttribute(
      "href",
      "https://halvo.example.org/docs",
    );
    expect(document.querySelector('a[href^="javascript:"]')).toBeNull();
  });

  // AC: SPEC-0010 AC-06
  it("shows onboarding hints and the admins-without-MFA notice when present", async () => {
    signIn();
    network.use(
      onGet("/api/application/dashboard", () =>
        json({
          panel_version: "1.0.0",
          help_links: [],
          admins_without_mfa: 2,
          onboarding_nodes: true,
          onboarding_eggs: false,
          onboarding_mail: true,
        }),
      ),
    );
    renderApp("/admin");
    expect(await screen.findByText("2 admins have no second factor")).toBeVisible();
    expect(document.querySelector("[data-hint=nodes]")).not.toBeNull();
    expect(document.querySelector("[data-hint=mail]")).not.toBeNull();
    expect(document.querySelector("[data-hint=eggs]")).toBeNull();
  });

  // AC: SPEC-0010 AC-06
  it("falls back to the caller's own servers without admin grants", async () => {
    signIn(makeUser({ root_admin: false }));
    network.use(
      onGet("/api/application/dashboard", () => problem("forbidden")),
      onGet("/api/client/dashboard", () =>
        json({
          servers: {
            total: 0,
            running: 0,
            starting: 0,
            stopping: 0,
            offline: 0,
            unknown: 0,
            installing: 0,
            suspended: 0,
          },
        }),
      ),
    );
    renderApp("/admin");
    expect(await screen.findByText(/You have no servers yet/)).toBeVisible();
  });
});

describe("branding (D17, D32)", () => {
  // AC: SPEC-0010 AC-06
  it("pre-checks type and size; the upload is the raw file as octet-stream", async () => {
    expect(brandingProblem("logo", { type: "image/svg+xml", size: 10 })).toBe("type");
    expect(brandingProblem("favicon", { type: "image/webp", size: 10 })).toBe("type");
    expect(brandingProblem("favicon", { type: "image/png", size: 64 * 1024 + 1 })).toBe("size");
    expect(brandingProblem("logo", { type: "image/webp", size: 512 * 1024 })).toBeUndefined();
    const seen: { type: string | null; bytes: number[] }[] = [];
    network.use(
      onPut("/api/application/settings/branding/{asset}", async ({ request }) => {
        seen.push({
          type: request.headers.get("Content-Type"),
          bytes: [...new Uint8Array(await request.arrayBuffer())],
        });
        return json({
          asset: "logo" as const,
          content_type: "image/png" as const,
          width: 1,
          height: 1,
          size_bytes: 4,
          updated_at: "2026-11-25T08:00:00Z",
        });
      }),
    );
    const file = new Blob([new Uint8Array([0x89, 0x50, 0x4e, 0x47])], { type: "image/png" });
    await uploadBranding("logo", file);
    expect(seen).toEqual([{ type: "application/octet-stream", bytes: [0x89, 0x50, 0x4e, 0x47] }]);
  });

  // AC: SPEC-0010 AC-06
  it("previews only the served file on the settings page", async () => {
    signIn();
    network.use(onGet("/api/application/settings", () => json({ data: [] })));
    renderApp("/admin/settings#appearance");
    const logo = await screen.findByRole("img", { name: "Current logo", hidden: true });
    expect(logo.getAttribute("src")).toMatch(/^\/branding\/logo\.png\?v=/);
    expect(document.querySelector('img[src^="blob:"], img[src^="data:"]')).toBeNull();
  });

  // Task: TASK-0640
  it("keeps the remove button while a replaced logo loads", async () => {
    signIn();
    network.use(
      onGet("/api/application/settings", () => json({ data: [] })),
      onPut("/api/application/settings/branding/{asset}", () =>
        json({
          asset: "logo" as const,
          content_type: "image/png" as const,
          width: 1,
          height: 1,
          size_bytes: 4,
          updated_at: "2026-11-25T08:00:00Z",
        }),
      ),
    );
    renderApp("/admin/settings#appearance");
    fireEvent.load(await screen.findByRole("img", { name: "Current logo", hidden: true }));
    const remove = await screen.findByRole("button", { name: "Remove the logo" });
    const input = document.querySelector('[data-branding="logo"] input[type=file]');
    if (input === null) throw new Error("No file input for the logo");
    fireEvent.change(input, {
      target: { files: [new File([new Uint8Array(4)], "logo.png", { type: "image/png" })] },
    });
    expect(await screen.findByText(/^The logo was saved/)).toBeVisible();
    // The new picture has not loaded yet; the same button still stands there.
    expect(screen.getByRole("button", { name: "Remove the logo" })).toBe(remove);
  });
});

describe("no access (403) on every admin page (F11)", () => {
  const cases: [string, string, () => void][] = [
    [
      "/admin/roles",
      "You do not have permission to see the roles.",
      () => network.use(onGet("/api/application/roles", () => problem("forbidden"))),
    ],
    [
      "/admin/roles/rol_01jd0000000000000000000001",
      "You do not have permission to see this role.",
      () =>
        network.use(
          onGet("/api/application/roles/{role_id}", () => problem("forbidden")),
          onGet("/api/application/nodes", () => problem("forbidden")),
        ),
    ],
    [
      "/admin/users",
      "You do not have permission to see the users.",
      () =>
        network.use(
          onGet("/api/application/users", () => problem("forbidden")),
          onGet("/api/application/roles", () => problem("forbidden")),
        ),
    ],
    [
      "/admin/users/usr_01jd0000000000000000000002",
      "You do not have permission to see this user.",
      () => network.use(onGet("/api/application/users/{user_id}", () => problem("forbidden"))),
    ],
    [
      "/admin/health",
      "You do not have permission to see the health checks.",
      () => network.use(onGet("/api/application/health", () => problem("forbidden"))),
    ],
    [
      "/admin/logs",
      "You do not have permission to read the panel logs.",
      () => network.use(onGet("/api/application/logs", () => problem("forbidden"))),
    ],
    [
      "/admin/settings",
      "You do not have permission to see the instance settings.",
      () => network.use(onGet("/api/application/settings", () => problem("forbidden"))),
    ],
    [
      "/admin/settings/mail",
      "You do not have permission to see the instance settings.",
      () => network.use(onGet("/api/application/settings", () => problem("forbidden"))),
    ],
  ];
  for (const [path, text, serve] of cases) {
    // AC: SPEC-0010 AC-06
    it(`${path} shows no access and no actions for a session the panel refuses`, async () => {
      signIn(makeUser({ root_admin: false }));
      serve();
      renderApp(path);
      expect(await screen.findByText(text)).toBeVisible();
      expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
      for (const name of ["New role", "New user"]) {
        expect(screen.queryByRole("link", { name })).toBeNull();
      }
      for (const name of ["Run checks now", "Create a new token", "Delete role", "Save"]) {
        expect(screen.queryByRole("button", { name })).toBeNull();
      }
    });
  }
});
