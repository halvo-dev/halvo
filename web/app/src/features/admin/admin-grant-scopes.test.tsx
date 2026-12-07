// SPEC-0010 D27, D53 (TASK-0179 review rv0179): actions inside a page follow
// the grant on the resource's node, log deletion needs admin.settings.manage
// (D12), and the creation pages are only for holders of the manage key. A
// 403 refetches the grants and the offer goes away. The UI only hides; the
// panel decides every request (S-01).
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { AdminGrants } from "@/lib/admin-grants";
import { makeAdminBackup } from "@/mocks/backup-fixtures";
import { makeAdminServer, makeNode, makeResourceServer, makeUser } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPost, problem } from "@/mocks/http";
import { clientServerFor } from "@/mocks/merged-server-page";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

/** TASK-0298: the role editor names a box by its description; the key is its row's data. */
function permissionBox(key: string): HTMLInputElement {
  const box = document.querySelector<HTMLInputElement>(
    `[data-permission="${key}"] input[type=checkbox]`,
  );
  if (box === null) throw new Error(`No permission box for ${key}`);
  return box;
}

const NODE_A = "node_01jd0000000000000000000001";
const NODE_B = "node_01jd0000000000000000000002";
const holder = makeUser({ id: "usr_01jd0000000000000000000007", root_admin: false });
type Grant = AdminGrants["grants"][number];

function grant(permission: string, nodeIds: string[] | null): Grant {
  return { permission, scope: { all: nodeIds === null, node_ids: nodeIds ?? [] } };
}

/** Serves `first` until a 403 refetch, then `after` (a role narrowed meanwhile). */
function serveGrantsThen(first: Grant[], after: Grant[]): () => number {
  let fetched = 0;
  network.use(
    onGet("/api/client/account/admin-grants", () => {
      fetched += 1;
      return json({ root: false, grants: fetched === 1 ? first : after, auth_version: fetched });
    }),
  );
  return () => fetched;
}

describe("resource controls follow the server's node (F1)", () => {
  function serveServer(unlimited: { disk: boolean; cpu: boolean } | undefined) {
    const server = makeResourceServer({
      node_id: NODE_A,
      limits: {
        memory_mib: 8192,
        cpu_percent: 400,
        disk_mib: 20_480,
        ...(unlimited !== undefined ? { unlimited } : {}),
      },
    });
    const admin = makeAdminServer({ server });
    network.use(
      onGet("/api/application/servers/{server_id}", () => json(admin)),
      // TASK-0435: the merged server page reads the server through the client API too.
      clientServerFor(admin),
    );
    return admin;
  }

  it("offers no Unlimited on node A when admin.servers.unlimited is held on node B only", async () => {
    signIn(holder, [
      grant("admin.servers.read", [NODE_A]),
      grant("admin.servers.resources", [NODE_A]),
      grant("admin.servers.unlimited", [NODE_B]),
    ]);
    const admin = serveServer(undefined);
    const { user } = renderApp(`/servers/${admin.server.id}/startup`);
    await user.click(await screen.findByRole("button", { name: "Edit resources" }));
    const dialog = await screen.findByRole("dialog", { name: "Resources of Lobby" });
    expect(within(dialog).queryByLabelText("Unlimited disk")).not.toBeInTheDocument();
    expect(within(dialog).getByLabelText("RAM (container, MiB)")).toBeEnabled();
  });

  it("keeps an unlimited server's limits locked when the key is held on another node", async () => {
    signIn(holder, [
      grant("admin.servers.read", [NODE_A]),
      grant("admin.servers.resources", [NODE_A]),
      grant("admin.servers.unlimited", [NODE_B]),
    ]);
    const admin = serveServer({ disk: true, cpu: false });
    const { user } = renderApp(`/servers/${admin.server.id}/startup`);
    await user.click(await screen.findByRole("button", { name: "Edit resources" }));
    const dialog = await screen.findByRole("dialog", { name: "Resources of Lobby" });
    expect(within(dialog).queryByLabelText("Unlimited disk")).not.toBeInTheDocument();
    expect(within(dialog).getByLabelText("RAM (container, MiB)")).toBeDisabled();
    expect(dialog).toHaveTextContent(/Changing its limits, CPU mode or cores needs the permission/);
  });

  it("offers Unlimited when the key is held on the server's node", async () => {
    signIn(holder, [
      grant("admin.servers.read", [NODE_A]),
      grant("admin.servers.resources", [NODE_A]),
      grant("admin.servers.unlimited", [NODE_A]),
    ]);
    const admin = serveServer(undefined);
    const { user } = renderApp(`/servers/${admin.server.id}/startup`);
    await user.click(await screen.findByRole("button", { name: "Edit resources" }));
    const dialog = await screen.findByRole("dialog", { name: "Resources of Lobby" });
    expect(within(dialog).getByLabelText("Unlimited disk")).toBeVisible();
  });

  it("offers backup management only on the node admin.backups.manage covers", async () => {
    signIn(holder, [
      grant("admin.backups.read", [NODE_A, NODE_B]),
      grant("admin.backups.manage", [NODE_B]),
    ]);
    const onA = makeAdminBackup({ name: "Backup on A", node_id: NODE_A });
    const onB = makeAdminBackup({
      id: "bkp_01jd0000000000000000000009",
      name: "Backup on B",
      node_id: NODE_B,
    });
    network.use(
      onGet("/api/application/backups", () => json({ data: [onA, onB], next_cursor: null })),
      onGet("/api/application/nodes", () =>
        json({ data: [makeNode(), makeNode({ id: NODE_B, name: "node-2" })], next_cursor: null }),
      ),
    );
    const { user } = renderApp("/admin/backups");
    // TASK-0290: the actions live in a row menu, rendered only with admin.backups.manage.
    const rowB = (await screen.findByRole("rowheader", { name: /Backup on B/ }))
      .parentElement as HTMLElement;
    await user.click(within(rowB).getByRole("button", { name: "Actions for Backup on B" }));
    const menu = await screen.findByRole("menu");
    expect(within(menu).getByRole("menuitem", { name: /Delete/ })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    const rowA = screen.getByRole("rowheader", { name: /Backup on A/ })
      .parentElement as HTMLElement;
    expect(within(rowA).queryByRole("button", { name: "Actions for Backup on A" })).toBeNull();
  });
});

describe("log deletion needs admin.settings.manage (F2, D12)", () => {
  function serveLogs() {
    let deletes = 0;
    network.use(
      onGet("/api/application/logs", () =>
        json({ data: [{ date: "2026-11-20", size_bytes: 100, parts: 1 }] }),
      ),
      onGet("/api/application/logs/{date}", () =>
        json({ date: "2026-11-20", lines: [], next_cursor: null }),
      ),
      onDelete("/api/application/logs/{date}", () => {
        deletes += 1;
        return problem("forbidden");
      }),
    );
    return () => deletes;
  }

  it("offers no deletion to a holder of admin.logs.read only", async () => {
    signIn(holder, [grant("admin.logs.read", null)]);
    serveLogs();
    renderApp("/admin/logs");
    expect(await screen.findByRole("link", { name: "Download the day" })).toBeVisible();
    expect(screen.queryByRole("button", { name: "Delete the day" })).toBeNull();
  });

  it("offers it with admin.settings.manage and withdraws it when a 403 shows the grant is gone", async () => {
    signIn(holder);
    const fetched = serveGrantsThen(
      [grant("admin.logs.read", null), grant("admin.settings.manage", null)],
      [grant("admin.logs.read", null)],
    );
    const deletes = serveLogs();
    const { user } = renderApp("/admin/logs");
    await user.click(await screen.findByRole("button", { name: "Delete the day" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete the day" }));
    await waitFor(() => expect(deletes()).toBe(1));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(screen.queryByRole("button", { name: "Delete the day" })).toBeNull();
    expect(fetched()).toBe(2);
  });
});

describe("creation pages need the manage key (F3)", () => {
  it("shows no role form on the direct URL to a holder of admin.roles.read", async () => {
    signIn(holder, [grant("admin.roles.read", null)]);
    renderApp("/admin/roles/new");
    expect(await screen.findByText("You do not have permission to create roles.")).toBeVisible();
    expect(screen.queryByRole("button", { name: "Create role" })).toBeNull();
  });

  it("shows no user form on the direct URL to a holder of admin.users.read", async () => {
    signIn(holder, [grant("admin.users.read", null)]);
    network.use(onGet("/api/application/roles", () => json({ data: [], next_cursor: null })));
    renderApp("/admin/users/new");
    expect(await screen.findByText("You do not have permission to create users.")).toBeVisible();
    expect(screen.queryByRole("button", { name: "Create user" })).toBeNull();
  });

  it("shows the forms to holders of the manage keys", async () => {
    signIn(holder, [grant("admin.roles.manage", null), grant("admin.users.manage", null)]);
    network.use(onGet("/api/application/roles", () => json({ data: [], next_cursor: null })));
    const { unmount } = renderApp("/admin/roles/new");
    expect(await screen.findByRole("button", { name: "Create role" })).toBeVisible();
    unmount();
    renderApp("/admin/users/new");
    expect(await screen.findByRole("button", { name: "Create user" })).toBeVisible();
  });

  it("replaces the role form when a 403 shows the grant was revoked", async () => {
    signIn(holder);
    serveGrantsThen(
      [grant("admin.roles.manage", null), grant("admin.roles.read", null)],
      [grant("admin.roles.read", null)],
    );
    network.use(onPost("/api/application/roles", () => problem("forbidden")));
    const { user } = renderApp("/admin/roles/new");
    await user.type(await screen.findByLabelText("Name"), "Ops");
    await user.click(permissionBox("admin.users.read"));
    await user.click(screen.getByRole("button", { name: "Create role" }));
    expect(await screen.findByText("You do not have permission to create roles.")).toBeVisible();
    expect(screen.queryByRole("button", { name: "Create role" })).toBeNull();
  });
});
