// SPEC-0014 D60, negative case 1 (TASK-0137): the install output only for
// admins holding admin.servers.install_log on the server's node, and only on
// a node that has the install stream (not node_outdated).
import { describe, expect, it } from "vitest";
import { canReadInstallLog, installLogClient } from "@/features/admin-servers/install-output";
import type { CurrentUser } from "@/lib/permissions";
import { makeServer, makeUser } from "@/mocks/fixtures";

const server = makeServer({ node_outdated: false });
const holder = (keys: string[], nodeIds: string[] = [server.node_id]): CurrentUser => ({
  ...makeUser({ root_admin: false }),
  adminGrants: {
    root: false,
    grants: keys.map((permission) => ({
      permission,
      scope: { all: false, node_ids: nodeIds },
    })),
  } as CurrentUser["adminGrants"] & object,
});

describe("canReadInstallLog", () => {
  // AC: SPEC-0014 AC-10
  it("needs admin.servers.install_log on the server's node", () => {
    expect(canReadInstallLog(holder(["admin.servers.install_log"]), server)).toBe(true);
    expect(canReadInstallLog(holder(["admin.servers.read"]), server)).toBe(false);
    expect(
      canReadInstallLog(
        holder(["admin.servers.install_log"], ["node_01jd0000000000000000000009"]),
        server,
      ),
    ).toBe(false);
    expect(canReadInstallLog(undefined, server)).toBe(false);
  });

  // AC: SPEC-0014 AC-10
  it("is hidden on an outdated node or a panel that does not report it", () => {
    const root = makeUser({ root_admin: true });
    expect(canReadInstallLog(root, server)).toBe(true);
    expect(canReadInstallLog(root, makeServer({ node_outdated: true }))).toBe(false);
    expect(canReadInstallLog(root, makeServer())).toBe(false);
  });
});

describe("installLogClient", () => {
  // AC: SPEC-0014 AC-10
  it("refuses a log_url outside the server's install log path", () => {
    const token = {
      token: "t",
      expires_at: "2026-11-27T10:00:00Z",
      socket_url:
        "wss://node.example.com/api/servers/srv_01jd0000000000000000000001/install/stream",
    };
    expect(() =>
      installLogClient(
        {
          ...token,
          log_url:
            "https://node.example.com/api/servers/srv_01jd0000000000000000000002/install/log",
        },
        "srv_01jd0000000000000000000001",
      ),
    ).toThrow();
    expect(() =>
      installLogClient(
        {
          ...token,
          log_url:
            "https://node.example.com/api/servers/srv_01jd0000000000000000000001/install/log",
        },
        "srv_01jd0000000000000000000001",
      ),
    ).not.toThrow();
  });
});
