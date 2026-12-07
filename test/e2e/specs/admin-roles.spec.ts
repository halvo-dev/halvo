// SPEC-0010 AC-07, roles part (TASK-0096): a node-restricted admin manages
// only their node's servers, and demotion ends the session, on the shipped
// panel (D1, D3–D6, D25, D27; T-A04).
//
// - Roles (TASK-0091): the run's root admin creates two node-restricted
//   roles: the server keys on the M1 node (A) and `admin.nodes.manage` on a
//   second, never enrolled node (B). A node-independent key with a node
//   list is refused (D4); a user without a role key neither reads nor
//   creates roles (D5).
// - Assignment and node scopes (TASK-0092): with both roles the delegate
//   sees exactly node A's servers, reads and changes a node-A server (details,
//   suspension), sees node B (manage implies read, D3) but not node A — the
//   server keys on A grant no node read there (D27) — and reaches no
//   node-independent resource (users, roles, eggs, settings). The SPA shows
//   only the sections those grants allow (TASK-0179, D53).
// - Revocation (D6, S-03): moving the role to node B ends the delegate's
//   session, and afterwards node A's server is 404 like a missing one (D4);
//   removing the roles ends the session again and leaves no admin access;
//   a role in use is not deleted (role_in_use). Revoking a second root
//   admin's flag needs the human root in sudo (D25) and ends that session.

import {
  type AdminServerList,
  type AdminUser,
  adminAccount,
  adminPasswordLabel,
  createRole,
  type NodeList,
  ROLES,
  type Role,
  type RoleList,
  setUserRoles,
} from "../harness/admin.ts";
import { api, apiOK, authState, loginAs, ownedServer, sudoPassword } from "../harness/auth.ts";
import { expect, login, registerBodySecrets, type Session, test } from "../harness/fixtures.ts";
import { call, refused, userId } from "../harness/network.ts";
import type { RunState } from "../harness/run-state.ts";
import { routes } from "../harness/ui.ts";

test.describe.configure({ mode: "serial" });

const SERVERS_ROLE = "E2E servers on node A";
const NODES_ROLE = "E2E nodes on node B";
const SERVER_A = "e2e-admin-node-a";
/** The keys of the node-A role: read (implied anyway, D3), details and suspension. */
const SERVER_KEYS = [
  "admin.servers.read",
  "admin.servers.details",
  "admin.servers.suspend",
] as const;

/** Shared between the serial tests of this file. */
const shared: {
  nodeB?: string;
  serversRole?: string;
  nodesRole?: string;
  serverA?: string;
  delegateId?: string;
} = {};

function nodeA(state: RunState): string {
  if (state.nodeId === undefined) throw new Error("M1 did not enroll the node");
  return state.nodeId;
}

function need<K extends keyof typeof shared>(key: K): string {
  const v = shared[key];
  if (v === undefined) throw new Error(`an earlier test of admin-roles did not set ${key}`);
  return v;
}

/** The node IDs of every server the session's admin list shows (one page, at most 100). */
async function listedServers(s: Session, url: string) {
  const list = await apiOK<AdminServerList>(
    s.page,
    url,
    "GET",
    "/api/application/servers?limit=100",
    200,
  );
  expect(list.next_cursor, "one page holds the run's servers").toBeNull();
  return list.data;
}

async function listedNodes(s: Session, url: string): Promise<string[]> {
  const list = await apiOK<NodeList>(s.page, url, "GET", "/api/application/nodes", 200);
  return list.data.map((n) => n.id).sort();
}

/** The session ended: the next request finds no session (D6 bumps auth_version in the change's transaction). */
async function expectSessionEnded(s: Session, what: string): Promise<void> {
  await expect.poll(() => authState(s.page), { message: what, timeout: 5_000 }).toBe("none");
}

// AC: SPEC-0010 AC-07
test("AC-07: node-restricted roles, node-independent keys and the role grant rule (D1, D4, D5)", async ({
  run: state,
  openSession,
}) => {
  const url = state.panelURL;
  const root = await openSession("admin-root", { access: "privileged" });
  await loginAs(root, state.admin, "admin-password", "authenticated");

  await test.step("a second node, never enrolled, for the node restriction", async () => {
    const res = await root.page.request.post("/api/application/nodes", {
      headers: { Origin: url },
      data: { name: "e2e-admin-node-b", public_url: "http://127.0.0.1:9" },
    });
    const body = (await res.json()) as { node?: { id: string } };
    registerBodySecrets(body); // its enrollment token and command
    expect(res.status(), "create node B").toBe(201);
    shared.nodeB = body.node?.id;
    expect(shared.nodeB).toMatch(/^node_[0-9a-z]{26}$/);
  });

  await test.step("two node-restricted roles (D1, D4)", async () => {
    const servers = await createRole(root.page, url, {
      name: SERVERS_ROLE,
      description: "Server keys on the M1 node only",
      permissions: [...SERVER_KEYS],
      nodes: { all: false, node_ids: [nodeA(state)] },
    });
    expect(servers).toMatchObject({
      name: SERVERS_ROLE,
      nodes: { all: false, node_ids: [nodeA(state)] },
      user_count: 0,
    });
    expect([...servers.permissions].sort()).toEqual([...SERVER_KEYS].sort());
    const nodes = await createRole(root.page, url, {
      name: NODES_ROLE,
      permissions: ["admin.nodes.manage"],
      nodes: { all: false, node_ids: [need("nodeB")] },
    });
    expect(nodes.nodes).toEqual({ all: false, node_ids: [need("nodeB")] });
    shared.serversRole = servers.id;
    shared.nodesRole = nodes.id;
    const list = await apiOK<RoleList>(root.page, url, "GET", ROLES, 200);
    expect(
      list.data
        .filter((r) => r.id === servers.id || r.id === nodes.id)
        .map((r) => [r.name, r.user_count]),
    ).toEqual(
      expect.arrayContaining([
        [SERVERS_ROLE, 0],
        [NODES_ROLE, 0],
      ]),
    );
  });

  await test.step("a node-independent key is granted only by an unrestricted role (D4)", async () => {
    for (const permission of ["admin.users.read", "admin.settings.read", "admin.roles.read"]) {
      expect(
        await refused(root.page, url, "POST", ROLES, {
          name: `E2E ${permission} on node A`,
          permissions: [permission],
          nodes: { all: false, node_ids: [nodeA(state)] },
        }),
        `${permission} with a node list`,
      ).toMatchObject({ status: 422, code: "validation_failed" });
    }
  });

  await test.step("without a role key nobody reads or creates roles (D5)", async () => {
    const delegate = await openSession("admin-delegate-plain", { access: "nonPrivileged" });
    await loginAs(
      delegate,
      adminAccount("delegate"),
      adminPasswordLabel("delegate"),
      "authenticated",
    );
    expect(await refused(delegate.page, url, "GET", ROLES)).toMatchObject({
      status: 403,
      code: "forbidden",
    });
    expect(
      await refused(delegate.page, url, "POST", ROLES, {
        name: "E2E self-made role",
        permissions: ["admin.servers.read"],
      }),
    ).toMatchObject({ status: 403, code: "forbidden" });
  });
});

// AC: SPEC-0010 AC-07
test("AC-07: a node-restricted admin manages only their node's servers (D3, D4, D27)", async ({
  run: state,
  openSession,
}) => {
  const url = state.panelURL;
  const root = await openSession("admin-root", { access: "privileged" });
  await loginAs(root, state.admin, "admin-password", "authenticated");

  await test.step("a server of e2e-user on node A; both roles to the delegate", async () => {
    shared.serverA = await ownedServer(root, state.user, SERVER_A);
    shared.delegateId = await userId(root.page, url, adminAccount("delegate").email);
    const user = await setUserRoles(root.page, url, need("delegateId"), [
      need("serversRole"),
      need("nodesRole"),
    ]);
    expect(user.roles.map((r) => r.id).sort()).toEqual(
      [need("serversRole"), need("nodesRole")].sort(),
    );
    const role = await apiOK<Role>(root.page, url, "GET", `${ROLES}/${need("serversRole")}`, 200);
    expect(role.user_count).toBe(1);
  });

  const s = await openSession("admin-delegate", { access: "nonPrivileged" });
  await loginAs(s, adminAccount("delegate"), adminPasswordLabel("delegate"), "authenticated");
  const serverA = need("serverA");

  await test.step("the server list holds node A's servers only, the new one included (D4)", async () => {
    const listed = await listedServers(s, url);
    expect(listed.map((x) => x.id)).toContain(serverA);
    expect([...new Set(listed.map((x) => x.node_id))]).toEqual([nodeA(state)]);
    // Root sees the same servers: the filter hides nothing of node A.
    const all = await listedServers(root, url);
    expect(listed.map((x) => x.id).sort()).toEqual(
      all
        .filter((x) => x.node_id === nodeA(state))
        .map((x) => x.id)
        .sort(),
    );
  });

  await test.step("the delegate reads and changes node A's server (details, suspension)", async () => {
    await apiOK(s.page, url, "GET", `/api/application/servers/${serverA}`, 200);
    await apiOK(s.page, url, "PATCH", `/api/application/servers/${serverA}/details`, 200, {
      description: "Managed through the node-A role",
    });
    const suspended = await apiOK<{ suspended: boolean }>(
      s.page,
      url,
      "POST",
      `/api/application/servers/${serverA}/suspension`,
      200,
      { suspended: true },
    );
    expect(suspended.suspended).toBe(true);
    const resumed = await apiOK<{ suspended: boolean }>(
      s.page,
      url,
      "POST",
      `/api/application/servers/${serverA}/suspension`,
      200,
      { suspended: false },
    );
    expect(resumed.suspended).toBe(false);
    expect(
      await refused(s.page, url, "POST", `/api/application/servers/${serverA}/reinstall`, {}),
      "a key the roles do not hold",
    ).toMatchObject({ status: 403, code: "forbidden" });
  });

  await test.step("per-permission node scopes: node B readable, node A not (D3, D27)", async () => {
    expect(await listedNodes(s, url), "only the node the nodes role covers").toEqual([
      need("nodeB"),
    ]);
    await apiOK(s.page, url, "GET", `/api/application/nodes/${need("nodeB")}`, 200);
    expect(
      await refused(s.page, url, "GET", `/api/application/nodes/${nodeA(state)}`),
      "server keys on node A grant no node read there",
    ).toMatchObject({ status: 404, code: "not_found" });
  });

  await test.step("no node-independent resource (D4)", async () => {
    for (const path of [
      "/api/application/users",
      ROLES,
      "/api/application/eggs",
      "/api/application/settings",
      "/api/application/backup-targets",
    ]) {
      expect(await refused(s.page, url, "GET", path), path).toMatchObject({
        status: 403,
        code: "forbidden",
      });
    }
  });
});

// AC: SPEC-0010 AC-07
test("AC-07 (UI): the delegated admin sees only the sections the roles grant (D53)", async ({
  openSession,
}) => {
  const s = await openSession("admin-delegate-ui", { access: "nonPrivileged" });
  await login(s, adminAccount("delegate"), adminPasswordLabel("delegate"));
  const { page } = s;
  await page.goto("/admin/servers");
  const nav = page.getByRole("navigation", { name: "Main", exact: true }).first();
  await expect(nav.getByRole("link", { name: "All servers", exact: true })).toBeVisible();
  // The navigation groups start closed except the current page's (TASK-0253):
  // open every group the roles show, so the hidden sections below are absent
  // because of the grants, not because a closed group hides them.
  const closed = nav.locator('[data-nav-group][aria-expanded="false"]');
  while ((await closed.count()) > 0) {
    await closed.first().click();
  }
  await expect(nav.getByRole("link", { name: "Nodes", exact: true })).toBeVisible();
  for (const hidden of ["Users", "Roles", "Eggs", "Settings", "Health", "Panel logs"]) {
    await expect(nav.getByRole("link", { name: hidden, exact: true }), hidden).toHaveCount(0);
  }
  await expect(page.getByRole("main").getByRole("link", { name: SERVER_A })).toBeVisible();
  expect(new URL(page.url()).pathname).not.toBe(routes.login);
});

// AC: SPEC-0010 AC-07
test("AC-07: moving the role, the demotion and the root revocation end the session (D6, D25, S-03)", async ({
  run: state,
  openSession,
}) => {
  const url = state.panelURL;
  const root = await openSession("admin-root", { access: "privileged" });
  await loginAs(root, state.admin, "admin-password", "authenticated");
  const serverA = need("serverA");
  const delegateAccount = adminAccount("delegate");
  const delegatePassword = adminPasswordLabel("delegate");

  await test.step("moving the servers role to node B ends the delegate's session (D6)", async () => {
    const s = await openSession("admin-delegate-before-move", { access: "nonPrivileged" });
    await loginAs(s, delegateAccount, delegatePassword, "authenticated");
    await apiOK(s.page, url, "GET", `/api/application/servers/${serverA}`, 200);
    const moved = await apiOK<Role>(
      root.page,
      url,
      "PATCH",
      `${ROLES}/${need("serversRole")}`,
      200,
      { nodes: { all: false, node_ids: [need("nodeB")] } },
    );
    expect(moved.nodes).toEqual({ all: false, node_ids: [need("nodeB")] });
    await expectSessionEnded(s, "the role change revoked the holder's session");
  });

  await test.step("after the move node A's server is 404 like a missing one (D4)", async () => {
    const s = await openSession("admin-delegate-after-move", { access: "nonPrivileged" });
    await loginAs(s, delegateAccount, delegatePassword, "authenticated");
    expect((await listedServers(s, url)).map((x) => x.id)).not.toContain(serverA);
    for (const [method, path, body] of [
      ["GET", `/api/application/servers/${serverA}`, undefined],
      ["PATCH", `/api/application/servers/${serverA}/details`, { description: "x" }],
      ["POST", `/api/application/servers/${serverA}/suspension`, { suspended: true }],
      ["GET", `/api/application/nodes/${nodeA(state)}`, undefined],
    ] as const) {
      expect(await refused(s.page, url, method, path, body), `${method} ${path}`).toMatchObject({
        status: 404,
        code: "not_found",
      });
    }
    expect(
      await refused(s.page, url, "GET", "/api/application/servers/srv_00000000000000000000000000"),
      "a server that does not exist answers the same",
    ).toMatchObject({ status: 404, code: "not_found" });
    await apiOK(s.page, url, "GET", `/api/application/nodes/${need("nodeB")}`, 200);
  });

  await test.step("a role in use is not deleted (D1)", async () => {
    expect(
      await refused(root.page, url, "DELETE", `${ROLES}/${need("serversRole")}`),
    ).toMatchObject({ status: 409, code: "role_in_use" });
  });

  await test.step("removing the roles ends the session and every admin access (D6)", async () => {
    const s = await openSession("admin-delegate-demoted", { access: "nonPrivileged" });
    await loginAs(s, delegateAccount, delegatePassword, "authenticated");
    await apiOK(s.page, url, "GET", `/api/application/nodes/${need("nodeB")}`, 200);
    const user = await setUserRoles(root.page, url, need("delegateId"), []);
    expect(user.roles).toEqual([]);
    await expectSessionEnded(s, "the demotion revoked the session");
    const again = await openSession("admin-delegate-plain-again", { access: "nonPrivileged" });
    await loginAs(again, delegateAccount, delegatePassword, "authenticated");
    for (const path of [
      "/api/application/servers",
      "/api/application/nodes",
      `/api/application/nodes/${need("nodeB")}`,
    ]) {
      expect(await refused(again.page, url, "GET", path), path).toMatchObject({
        status: 403,
        code: "forbidden",
      });
    }
    await apiOK(root.page, url, "DELETE", `${ROLES}/${need("serversRole")}`, 204);
    await apiOK(root.page, url, "DELETE", `${ROLES}/${need("nodesRole")}`, 204);
  });

  await test.step("revoking a root flag needs the human root in sudo and ends that session (D25)", async () => {
    const s = await openSession("admin-root2", { access: "nonPrivileged" });
    await loginAs(s, adminAccount("root2"), adminPasswordLabel("root2"), "authenticated");
    await apiOK(s.page, url, "GET", "/api/application/users?limit=1", 200);
    const root2 = await userId(root.page, url, adminAccount("root2").email);
    const path = `/api/application/users/${root2}/root`;
    expect((await api(root.page, url, "PUT", path, { root_admin: false })).problem).toMatchObject({
      status: 403,
      code: "sudo_required",
    });
    await sudoPassword(root, "admin-password");
    const revoked = await apiOK<AdminUser>(root.page, url, "PUT", path, 200, {
      root_admin: false,
    });
    expect(revoked.root_admin).toBe(false);
    await expectSessionEnded(s, "the root revocation revoked the session");
    const again = await openSession("admin-root2-demoted", { access: "nonPrivileged" });
    await loginAs(again, adminAccount("root2"), adminPasswordLabel("root2"), "authenticated");
    expect(await refused(again.page, url, "GET", "/api/application/users")).toMatchObject({
      status: 403,
      code: "forbidden",
    });
    // The run's root admin is unaffected.
    expect((await call(root.page, url, "GET", "/api/application/users?limit=1")).status).toBe(200);
  });
});
