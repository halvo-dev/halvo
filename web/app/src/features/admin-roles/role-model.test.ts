// SPEC-0010 D1–D5, D27, D30 (TASK-0095 AC-06): the role editor's model of the
// generated admin catalog — grouping, implications, node-independent keys and
// the stored form of a role.
import { type Permission, permissions } from "@halvo/permissions";
import { describe, expect, it } from "vitest";
import {
  checkRoleDraft,
  draftPermissions,
  draftScope,
  impliedBy,
  needsDominanceHint,
  nodeIndependent,
  type Role,
  roleDraft,
  roleGrantable,
  rolePermissionGroups,
  roleUpdate,
  storedPermissions,
} from "@/features/admin-roles/role-model";

function role(overrides: Partial<Role> = {}): Role {
  return {
    id: "rol_01jd0000000000000000000001",
    name: "Support",
    description: "",
    permissions: ["admin.servers.suspend"],
    nodes: { all: false, node_ids: ["node_a"] },
    user_count: 2,
    created_at: "2026-11-24T10:00:00Z",
    ...overrides,
  };
}

describe("the grouped admin catalog", () => {
  it("lists every admin_role key exactly once and nothing else", () => {
    const listed = rolePermissionGroups().flatMap((group) => group.keys);
    expect(new Set(listed).size).toBe(listed.length);
    expect([...listed].sort()).toEqual([...roleGrantable()].sort());
    for (const key of listed) {
      expect(permissions[key].scope).toBe("admin");
      expect(permissions[key].grantableTo).toContain("admin_role");
    }
    // Server scope keys never appear in a role.
    expect(listed.some((key) => key.startsWith("server."))).toBe(false);
  });

  it("puts the node-scoped groups first and read before manage", () => {
    const groups = rolePermissionGroups().map((group) => group.group);
    expect(groups.slice(0, 3)).toEqual(["servers", "nodes", "backups"]);
    const users = rolePermissionGroups().find((group) => group.group === "users")?.keys;
    expect(users?.[0]).toBe("admin.users.read");
    expect(users?.[1]).toBe("admin.users.manage");
  });
});

describe("implications (§ Permission implications)", () => {
  it("follows the catalog's implies, never the names", () => {
    const implied = impliedBy(["admin.servers.suspend", "admin.users.setup"]);
    expect(implied.get("admin.servers.read")).toEqual(["admin.servers.suspend"]);
    expect(implied.get("admin.users.read")).toEqual(["admin.users.setup"]);
    expect(implied.has("admin.servers.suspend")).toBe(false);
    // Every implication the editor shows is a catalog implication.
    for (const key of roleGrantable()) {
      for (const target of impliedBy([key]).keys()) {
        expect(permissions[key].implies).toContain(target);
      }
    }
  });

  it("stores only the keys no other selected key implies", () => {
    expect(
      storedPermissions(["admin.users.read", "admin.users.manage", "admin.health.read"]),
    ).toEqual(["admin.health.read", "admin.users.manage"]);
  });
});

describe("node restriction (D4)", () => {
  it("finds the keys a node-restricted role cannot hold", () => {
    expect(
      nodeIndependent(["admin.servers.read", "admin.users.read", "admin.eggs.manage"]),
    ).toEqual(["admin.eggs.manage", "admin.users.read"]);
  });

  it("refuses node-independent keys, an empty node set and more than 256 nodes", () => {
    const base = { ...roleDraft(), name: "Ops" };
    expect(
      checkRoleDraft({
        ...base,
        selected: new Set<Permission>(["admin.users.read"]),
        allNodes: false,
        nodeIds: new Set(["node_a"]),
      }),
    ).toEqual([{ field: "nodes", kind: "independent" }]);
    expect(
      checkRoleDraft({
        ...base,
        selected: new Set<Permission>(["admin.servers.read"]),
        allNodes: false,
      }),
    ).toEqual([{ field: "nodes", kind: "empty" }]);
    const many = new Set(Array.from({ length: 257 }, (_, index) => `node_${index}`));
    expect(
      checkRoleDraft({
        ...base,
        selected: new Set<Permission>(["admin.servers.read"]),
        allNodes: false,
        nodeIds: many,
      }),
    ).toEqual([{ field: "nodes", kind: "count" }]);
  });

  it("sends all nodes without node IDs and a restricted scope sorted", () => {
    expect(draftScope({ ...roleDraft(), allNodes: true, nodeIds: new Set(["x"]) })).toEqual({
      all: true,
      node_ids: [],
    });
    expect(draftScope({ ...roleDraft(), allNodes: false, nodeIds: new Set(["b", "a"]) })).toEqual({
      all: false,
      node_ids: ["a", "b"],
    });
  });
});

describe("the draft", () => {
  it("checks the name and the permissions like the contract", () => {
    expect(checkRoleDraft(roleDraft())).toEqual([
      { field: "name", kind: "empty" },
      { field: "permissions", kind: "empty" },
    ]);
    expect(
      checkRoleDraft({
        ...roleDraft(),
        name: "x".repeat(65),
        selected: new Set<Permission>(["admin.health.read"]),
      }),
    ).toEqual([{ field: "name", kind: "length" }]);
    expect(
      checkRoleDraft({
        ...roleDraft(),
        name: "bad\u0007name",
        selected: new Set<Permission>(["admin.health.read"]),
      }),
    ).toEqual([{ field: "name", kind: "control" }]);
  });

  it("sends only the changed fields of an edit", () => {
    const current = role();
    const unchanged = roleDraft(current);
    expect(roleUpdate(current, unchanged)).toEqual({});
    // Ticking the implied read key changes nothing stored.
    expect(
      roleUpdate(current, {
        ...unchanged,
        selected: new Set<Permission>(["admin.servers.suspend", "admin.servers.read"]),
      }),
    ).toEqual({});
    expect(roleUpdate(current, { ...unchanged, name: " Support 2 ", allNodes: true })).toEqual({
      name: "Support 2",
      nodes: { all: true, node_ids: [] },
    });
  });

  it("keeps stored keys the catalog does not know", () => {
    const draft = roleDraft(role({ permissions: ["admin.servers.read", "admin.future.thing"] }));
    expect(draft.unknown).toEqual(["admin.future.thing"]);
    expect(draftPermissions(draft)).toEqual(["admin.future.thing", "admin.servers.read"]);
  });

  it("asks for the dominance hint with user management keys (D52)", () => {
    expect(needsDominanceHint(["admin.users.manage"])).toBe(true);
    expect(needsDominanceHint(["admin.users.setup"])).toBe(true);
    expect(needsDominanceHint(["admin.users.read", "admin.servers.read"])).toBe(false);
  });
});
