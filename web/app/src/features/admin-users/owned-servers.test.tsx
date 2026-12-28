// Audit J-13 (TASK-0221): offboarding. A user who owns servers cannot be
// deleted (409 account_owns_servers), so the user page lists the servers the
// user owns (listAdminServers?owner_id) and transfers them in one go through
// the existing owner change; /admin/servers filters by owner.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Schemas } from "@/lib/api";
import { makeAdminServerListItem, makeDirectoryUser } from "@/mocks/fixtures";
import { json, onGet, onPatch, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

type AdminUser = Schemas["AdminUser"];

const USER_ID = "usr_01jd0000000000000000000002";
const HEIR_ID = "usr_01jd0000000000000000000003";
const LOBBY = "srv_01jd0000000000000000000001";
const SURVIVAL = "srv_01jd0000000000000000000002";

function makeAdminUser(overrides: Partial<AdminUser> = {}): AdminUser {
  return {
    id: USER_ID,
    username: "leaver",
    email: "leaver@example.com",
    email_verified: true,
    root_admin: false,
    suspended: false,
    suspended_at: null,
    setup_pending: false,
    has_password: true,
    mfa_enabled: false,
    roles: [],
    created_at: "2026-11-23T09:00:00Z",
    ...overrides,
  };
}

/** Owned servers by owner ID; records every list query. */
function serveServers(owned: Record<string, Schemas["AdminServerListItem"][]>) {
  const queries: URLSearchParams[] = [];
  network.use(
    onGet("/api/application/servers", ({ request }) => {
      const params = new URL(request.url).searchParams;
      queries.push(params);
      const owner = params.get("owner_id");
      const all = Object.values(owned).flat();
      return json({ data: owner === null ? all : (owned[owner] ?? []), next_cursor: null });
    }),
  );
  return queries;
}

function serveUserPage(user: AdminUser = makeAdminUser()) {
  network.use(
    onGet("/api/application/users/{user_id}", ({ params }) =>
      params.user_id === user.id ? json(user) : problem("not_found"),
    ),
    onGet("/api/application/roles", () => json({ data: [], next_cursor: null })),
    onGet("/api/application/settings", () => json({ data: [] })),
  );
}

const lobby = makeAdminServerListItem({ id: LOBBY, name: "Lobby", owner_id: USER_ID });
const survival = makeAdminServerListItem({ id: SURVIVAL, name: "Survival", owner_id: USER_ID });

describe("owned servers on the user page (J-13)", () => {
  it("lists the servers the user owns, filtered by the panel", async () => {
    signIn();
    serveUserPage();
    const queries = serveServers({ [USER_ID]: [lobby, survival] });
    renderApp(`/admin/users/${USER_ID}`);
    const section = await screen.findByRole("region", { name: "Owned servers" });
    expect(await within(section).findByRole("link", { name: "Lobby" })).toHaveAttribute(
      "href",
      `/admin/servers/${LOBBY}`,
    );
    expect(within(section).getByRole("link", { name: "Survival" })).toBeInTheDocument();
    expect(queries.some((params) => params.get("owner_id") === USER_ID)).toBe(true);
    expect(within(section).getByText("leaver owns 2 servers.")).toBeInTheDocument();
    const deleteSection = screen.getByRole("region", { name: "Status and deletion" });
    expect(deleteSection).toHaveTextContent(
      "The user still owns 2 servers. Transfer or delete them first",
    );
  });

  it("says when the user owns no server", async () => {
    signIn();
    serveUserPage();
    serveServers({});
    renderApp(`/admin/users/${USER_ID}`);
    const section = await screen.findByRole("region", { name: "Owned servers" });
    expect(await within(section).findByText("leaver owns no server.")).toBeInTheDocument();
    expect(within(section).queryByRole("button", { name: /^Transfer/ })).toBeNull();
  });

  it("transfers every owned server to another user and reports each result", async () => {
    signIn();
    serveUserPage();
    const owned = { [USER_ID]: [lobby, survival] };
    serveServers(owned);
    const patches: { id: string; body: Schemas["ServerDetailsUpdate"] }[] = [];
    network.use(
      onGet("/api/application/users", () =>
        json({
          data: [makeDirectoryUser({ id: HEIR_ID, username: "heir", email: "heir@example.com" })],
          next_cursor: null,
        }),
      ),
      onPatch("/api/application/servers/{server_id}/details", async ({ params, request }) => {
        const body = await request.json();
        patches.push({ id: params.server_id, body });
        if (params.server_id === SURVIVAL) return problem("forbidden");
        owned[USER_ID] = (owned[USER_ID] ?? []).filter((it) => it.id !== params.server_id);
        return json({
          id: params.server_id,
          name: "Lobby",
          description: "",
          external_id: null,
          owner_id: HEIR_ID,
        });
      }),
    );
    const { user } = renderApp(`/admin/users/${USER_ID}`);
    const section = await screen.findByRole("region", { name: "Owned servers" });
    await within(section).findByRole("link", { name: "Lobby" });
    await user.type(within(section).getByLabelText("Find a user by name or email"), "he");
    await user.click(
      await within(section).findByRole("button", { name: "heir <heir@example.com>" }),
    );
    await user.click(
      within(section).getByRole("button", {
        name: "Transfer 2 servers to heir <heir@example.com>",
      }),
    );
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent(/ends every open session/);
    await user.click(within(dialog).getByRole("button", { name: "Transfer servers" }));
    await waitFor(() => expect(patches).toHaveLength(2));
    expect(patches).toEqual([
      { id: LOBBY, body: { owner_id: HEIR_ID } },
      { id: SURVIVAL, body: { owner_id: HEIR_ID } },
    ]);
    const results = await within(section).findByRole("list", { name: "Transfer results" });
    expect(within(results).getByText(/Lobby/).closest("li")).toHaveTextContent("Transferred.");
    expect(
      within(results)
        .getByText(/Survival/)
        .closest("li"),
    ).toHaveTextContent("Not transferred:");
    // The list is read again: only the server that stayed is left.
    await waitFor(() =>
      expect(within(section).queryByRole("link", { name: "Lobby" })).not.toBeInTheDocument(),
    );
    expect(within(section).getByRole("link", { name: "Survival" })).toBeInTheDocument();
  });

  it("refuses to transfer without a chosen user", async () => {
    signIn();
    serveUserPage();
    serveServers({ [USER_ID]: [lobby] });
    const { user } = renderApp(`/admin/users/${USER_ID}`);
    const section = await screen.findByRole("region", { name: "Owned servers" });
    await within(section).findByRole("link", { name: "Lobby" });
    await user.click(within(section).getByRole("button", { name: "Transfer 1 server" }));
    expect(await within(section).findByRole("alert")).toHaveTextContent(
      "Choose the user who gets the servers first.",
    );
  });
});

describe("owner filter on /admin/servers (J-13)", () => {
  it("lists only the servers of the owner in the address and can clear the filter", async () => {
    signIn();
    serveUserPage();
    const foreign = makeAdminServerListItem({
      id: "srv_01jd0000000000000000000003",
      name: "Creative",
      owner_id: HEIR_ID,
    });
    const queries = serveServers({ [USER_ID]: [lobby], [HEIR_ID]: [foreign] });
    const { user, router } = renderApp(`/admin/servers?owner=${USER_ID}`);
    expect(await screen.findByRole("link", { name: "Lobby" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Creative" })).toBeNull();
    expect(queries.at(-1)?.get("owner_id")).toBe(USER_ID);
    // The owner filter is in the "Filters" panel.
    await user.click(screen.getByRole("button", { name: /^Filters/ }));
    expect(await screen.findByText(/Owner: leaver <leaver@example.com>/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Show the servers of every owner" }));
    expect(await screen.findByRole("link", { name: "Creative" })).toBeInTheDocument();
    expect(router.state.location.search).toEqual({});
  });

  it("filters by an owner picked from the directory", async () => {
    signIn();
    serveUserPage();
    serveServers({ [USER_ID]: [lobby], [HEIR_ID]: [] });
    network.use(
      onGet("/api/application/users", () =>
        json({
          data: [
            makeDirectoryUser({ id: USER_ID, username: "leaver", email: "leaver@example.com" }),
          ],
          next_cursor: null,
        }),
      ),
    );
    const { user, router } = renderApp("/admin/servers");
    await user.click(await screen.findByRole("button", { name: /^Filters/ }));
    await user.click(await screen.findByRole("button", { name: "Owner" }));
    await user.type(screen.getByLabelText("Find a user by name or email"), "le");
    await user.click(await screen.findByRole("button", { name: "leaver <leaver@example.com>" }));
    await waitFor(() => expect(router.state.location.search).toEqual({ owner: USER_ID }));
    expect(await screen.findByRole("link", { name: "Lobby" })).toBeInTheDocument();
  });

  it("ignores a malformed owner in the address", async () => {
    signIn();
    const queries = serveServers({ [USER_ID]: [lobby] });
    renderApp("/admin/servers?owner=not-a-user");
    expect(await screen.findByRole("link", { name: "Lobby" })).toBeInTheDocument();
    expect(queries.every((params) => params.get("owner_id") === null)).toBe(true);
  });
});
