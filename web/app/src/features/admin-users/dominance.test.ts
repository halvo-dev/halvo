// TASK-0490: the page's view of the dominance rule (SPEC-0010 D25, D52) must
// agree with `dominates` in internal/panel/auth/dominance.go wherever it
// answers "refused", and stay silent where the caller cannot see the data.
import { describe, expect, it } from "vitest";
import { type DominanceInput, provablyNotDominated } from "@/features/admin-users/dominance";
import type { AdminGrants } from "@/lib/admin-grants";
import type { Schemas } from "@/lib/api";

const ALL: Schemas["RoleNodeScope"] = { all: true, node_ids: [] };
const N1 = "node_01jd0000000000000000000001";
const N2 = "node_01jd0000000000000000000002";
const ROLE = "rol_01jd0000000000000000000001";

function actor(grants: AdminGrants["grants"], root = false): AdminGrants {
  return { root, grants, auth_version: 1 };
}

function input(overrides: Partial<DominanceInput> = {}): DominanceInput {
  return {
    actor: actor([]),
    target: {
      id: "usr_01jd0000000000000000000002",
      username: "player",
      email: "player@example.com",
      email_verified: true,
      root_admin: false,
      suspended: false,
      suspended_at: null,
      setup_pending: false,
      has_password: true,
      mfa_enabled: false,
      roles: [],
      created_at: "2026-11-23T09:00:00Z",
    },
    roles: [],
    serverNodes: [],
    serverKey: "admin.servers.delete",
    ...overrides,
  };
}

function role(permissions: Schemas["Role"]["permissions"], nodes = ALL): Schemas["Role"] {
  return {
    id: ROLE,
    name: "Operators",
    description: "",
    permissions,
    nodes,
    user_count: 1,
    created_at: "2026-11-24T10:00:00Z",
  };
}

const withRole = (r: Schemas["Role"]): Partial<DominanceInput> => ({
  target: { ...input().target, roles: [{ id: r.id, name: r.name }] },
  roles: [r],
});

describe("provablyNotDominated (D25, D52)", () => {
  it("a root target needs a root actor", () => {
    const target = { ...input().target, root_admin: true };
    expect(provablyNotDominated(input({ target, actor: actor([]) }))).toBe(true);
    expect(provablyNotDominated(input({ target, actor: actor([], true) }))).toBe(false);
  });

  it("a root actor dominates every other target", () => {
    const r = role(["admin.nodes.manage"]);
    expect(
      provablyNotDominated(input({ ...withRole(r), actor: actor([], true), serverNodes: [N1] })),
    ).toBe(false);
  });

  it("compares every role key, implications included, per node scope", () => {
    const manage = role(["admin.backups.manage"]);
    const held = [
      { permission: "admin.backups.manage" as const, scope: ALL },
      { permission: "admin.backups.read" as const, scope: ALL },
    ];
    expect(provablyNotDominated(input({ ...withRole(manage), actor: actor(held) }))).toBe(false);
    // The implied admin.backups.read is missing.
    expect(
      provablyNotDominated(input({ ...withRole(manage), actor: actor(held.slice(0, 1)) })),
    ).toBe(true);
    const onBoth = role(["admin.nodes.read"], { all: false, node_ids: [N1, N2] });
    const onOne = [
      { permission: "admin.nodes.read" as const, scope: { all: false, node_ids: [N1] } },
    ];
    expect(provablyNotDominated(input({ ...withRole(onBoth), actor: actor(onOne) }))).toBe(true);
    const everywhere = role(["admin.nodes.read"]);
    const onBothNodes = [
      { permission: "admin.nodes.read" as const, scope: { all: false, node_ids: [N1, N2] } },
    ];
    // Node scopes never cover "all nodes".
    expect(
      provablyNotDominated(input({ ...withRole(everywhere), actor: actor(onBothNodes) })),
    ).toBe(true);
    expect(provablyNotDominated(input({ ...withRole(onBoth), actor: actor(onBothNodes) }))).toBe(
      false,
    );
  });

  it("needs admin.servers.read and the class key on each node of the target's servers", () => {
    const read = { permission: "admin.servers.read" as const, scope: ALL };
    const deleteN1 = {
      permission: "admin.servers.delete" as const,
      scope: { all: false, node_ids: [N1] },
    };
    expect(provablyNotDominated(input({ serverNodes: [N1], actor: actor([read, deleteN1]) }))).toBe(
      false,
    );
    expect(
      provablyNotDominated(input({ serverNodes: [N1, N2], actor: actor([read, deleteN1]) })),
    ).toBe(true);
    expect(provablyNotDominated(input({ serverNodes: [N1], actor: actor([deleteN1]) }))).toBe(true);
  });

  it("stays silent where the caller cannot see the data", () => {
    const r = role(["admin.nodes.manage"]);
    // Grants not loaded, roles not readable, servers not readable.
    expect(provablyNotDominated(input({ ...withRole(r), actor: undefined }))).toBe(false);
    expect(provablyNotDominated(input({ ...withRole(r), roles: undefined }))).toBe(false);
    expect(provablyNotDominated(input({ serverNodes: undefined }))).toBe(false);
  });
});
