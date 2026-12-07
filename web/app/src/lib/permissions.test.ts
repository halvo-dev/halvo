import { allPermissions, permissions } from "@halvo/permissions";
import { describe, expect, it } from "vitest";
import type { AdminGrants } from "@/lib/admin-grants";
import { canPerform, isGrantableToSubuser, serverPermissionGroups } from "@/lib/permissions";
import { makeServer, makeUser, OWNER_PERMISSIONS } from "@/mocks/fixtures";

describe("canPerform (hides only; the panel decides, S-01)", () => {
  const admin = makeUser();
  const user = makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false });

  it("gives a root admin every admin permission", () => {
    for (const permission of allPermissions) {
      if (permissions[permission].scope === "admin") {
        expect(canPerform(admin, permission)).toBe(true);
        expect(canPerform(user, permission)).toBe(false);
      }
    }
  });

  // AC: SPEC-0005 AC-52
  it("reads server scope only from effective_permissions (D43, AC-52)", () => {
    const subuser = makeServer({
      owner_id: user.id,
      access: "subuser",
      effective_permissions: ["server.details.read", "server.console.read"],
    });
    expect(canPerform(user, "server.console.read", subuser)).toBe(true);
    expect(canPerform(user, "server.console.command", subuser)).toBe(false);
    expect(canPerform(user, "server.power.start", subuser)).toBe(false);
  });

  it("never derives server rights from owner_id or root_admin", () => {
    // The owner's ID on the server grants nothing when the panel sent no key.
    const owned = makeServer({ owner_id: user.id, effective_permissions: [] });
    for (const permission of OWNER_PERMISSIONS) {
      expect(canPerform(user, permission, owned)).toBe(false);
      expect(canPerform(admin, permission, owned)).toBe(false);
    }
    // Missing field (an older panel): nothing either.
    const { effective_permissions: _omitted, ...legacy } = makeServer();
    expect(canPerform(admin, "server.power.start", legacy)).toBe(false);
    // Server scope without a server: nothing.
    expect(canPerform(admin, "server.power.start")).toBe(false);
  });

  it("gives nobody without a session anything", () => {
    for (const permission of allPermissions) {
      expect(canPerform(undefined, permission, makeServer())).toBe(false);
    }
  });
});

describe("canPerform with admin grants (SPEC-0010 D53)", () => {
  const NODE_A = "node_01jd0000000000000000000001";
  const NODE_B = "node_01jd0000000000000000000002";
  const holder = makeUser({ id: "usr_01jd0000000000000000000003", root_admin: false });
  const grants: AdminGrants = {
    root: false,
    auth_version: 4,
    grants: [
      { permission: "admin.servers.read", scope: { all: false, node_ids: [NODE_A, NODE_B] } },
      { permission: "admin.servers.suspend", scope: { all: false, node_ids: [NODE_A] } },
      { permission: "admin.settings.read", scope: { all: true, node_ids: [] } },
    ],
  };
  const user = { ...holder, adminGrants: grants };

  it("holds a key on its nodes only, and without a node on any of them", () => {
    expect(canPerform(user, "admin.servers.suspend", { nodeId: NODE_A })).toBe(true);
    expect(canPerform(user, "admin.servers.suspend", { nodeId: NODE_B })).toBe(false);
    expect(canPerform(user, "admin.servers.suspend")).toBe(true);
    expect(canPerform(user, "admin.servers.read", { nodeId: NODE_B })).toBe(true);
  });

  it("reads a server's node for admin keys", () => {
    expect(canPerform(user, "admin.servers.suspend", makeServer({ node_id: NODE_A }))).toBe(true);
    expect(canPerform(user, "admin.servers.suspend", makeServer({ node_id: NODE_B }))).toBe(false);
  });

  it("holds an unrestricted key everywhere and nothing it was not granted", () => {
    expect(canPerform(user, "admin.settings.read")).toBe(true);
    expect(canPerform(user, "admin.settings.read", { nodeId: NODE_B })).toBe(true);
    expect(canPerform(user, "admin.settings.manage")).toBe(false);
    expect(canPerform(user, "admin.users.read")).toBe(false);
    expect(canPerform(user, "admin.servers.delete", { nodeId: NODE_A })).toBe(false);
  });

  it("treats root grants and the root flag as everything; no grants as nothing", () => {
    const root = { ...holder, adminGrants: { root: true, grants: [], auth_version: 1 } };
    for (const permission of allPermissions) {
      if (permissions[permission].scope !== "admin") continue;
      expect(canPerform(root, permission, { nodeId: NODE_B })).toBe(true);
      expect(canPerform(makeUser(), permission, { nodeId: NODE_B })).toBe(true);
      expect(canPerform(holder, permission)).toBe(false);
    }
  });

  it("never turns admin grants into server-scope rights", () => {
    const server = makeServer({ node_id: NODE_A, effective_permissions: [] });
    expect(canPerform(user, "server.power.start", server)).toBe(false);
    expect(canPerform(user, "server.power.start", { nodeId: NODE_A })).toBe(false);
  });
});

describe("the subuser permission catalog", () => {
  it("groups every server key once, in catalog groups", () => {
    const groups = serverPermissionGroups();
    const keys = groups.flatMap((group) => group.keys);
    expect(new Set(keys).size).toBe(keys.length);
    expect([...keys].sort()).toEqual([...OWNER_PERMISSIONS].sort());
    for (const { group, keys: members } of groups) {
      for (const key of members) expect(permissions[key].group).toBe(group);
    }
  });

  it("knows which keys a subuser can be given", () => {
    expect(isGrantableToSubuser("server.console.read")).toBe(true);
    expect(isGrantableToSubuser("admin.nodes.manage")).toBe(false);
  });
});
