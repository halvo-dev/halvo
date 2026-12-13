// TASK-0490 AC-04 (FT-P1 admin part, PRIV-NC): the "Export data" action on the
// admin user page — only with admin.users.export, sudo first, one JSON file
// named after the user and the date, the export kept out of the query cache
// and storage, the redacted-IP note, a target the caller does not dominate
// explained before sudo, and the 403/429/404 answers explained.
import { operationErrors } from "@halvo/api-client";
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { adminExportFileName } from "@/features/admin-users/export-user-section";
import type { Schemas } from "@/lib/api";
import { activateLocale, i18n } from "@/lib/i18n";
import { problemMessage } from "@/lib/problem-messages";
import { makeAccount, makeAdminServerListItem, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { makeAuthState, makeMfaStatus, serveAuthState, serveSudo } from "@/test/auth";
import { server as network } from "@/test/msw";

type AdminUser = Schemas["AdminUser"];
type Grants = Parameters<typeof signIn>[1];

const USER_ID = "usr_01jd0000000000000000000002";
const PAGE = `/admin/users/${USER_ID}`;
const MARKER = "203.0.113.77";
const ALL = { all: true, node_ids: [] };
const NODE_1 = "node_01jd0000000000000000000001";
const NODE_2 = "node_01jd0000000000000000000002";
/** A role holder who may export but not see IPs. */
const EXPORTER = [
  { permission: "admin.users.read", scope: ALL },
  { permission: "admin.users.export", scope: ALL },
  { permission: "admin.roles.read", scope: ALL },
] satisfies Grants;

function makeAdminUser(overrides: Partial<AdminUser> = {}): AdminUser {
  return {
    id: USER_ID,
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
    ...overrides,
  };
}

function exportBody(redacted = false): Schemas["AccountExport"] {
  return {
    format: "halvo.account-export.v1",
    exported_at: "2026-12-12T09:30:00Z",
    account: makeAccount({ id: USER_ID, username: "player", root_admin: false }),
    mfa: {
      factors: [],
      passkeys: 0,
      recovery_codes_remaining: 0,
      required: false,
      email_verified: true,
    },
    passkeys: [],
    identities: [],
    sessions: [
      {
        id: "ses_01jd0000000000000000000001",
        device_label: "Firefox on Linux",
        ip: redacted ? null : MARKER,
        user_agent: "Mozilla/5.0 (X11; Linux x86_64) Firefox/140.0",
        created_at: "2026-12-10T08:00:00Z",
        last_seen_at: "2026-12-12T09:00:00Z",
        remember: false,
        current: false,
        state: "authenticated",
        auth_method: "password",
      },
    ],
    api_keys: [],
    ssh_keys: [],
    servers: [],
    activity: [],
    ...(redacted ? { ip_redacted: true as const } : {}),
    truncated: [],
  };
}

function makeRole(overrides: Partial<Schemas["Role"]> = {}): Schemas["Role"] {
  return {
    id: "rol_01jd0000000000000000000001",
    name: "Operators",
    description: "",
    permissions: [],
    nodes: { all: true, node_ids: [] },
    user_count: 1,
    created_at: "2026-11-24T10:00:00Z",
    ...overrides,
  };
}

function serveUserPage(
  user: AdminUser = makeAdminUser(),
  {
    roles = [],
    servers = [],
  }: { roles?: Schemas["Role"][]; servers?: Schemas["AdminServerListItem"][] } = {},
) {
  network.use(
    onGet("/api/application/users/{user_id}", () => json(user)),
    onGet("/api/application/roles", () => json({ data: roles, next_cursor: null })),
    onGet("/api/application/servers", () => json({ data: servers, next_cursor: null })),
    onGet("/api/application/settings", () => json({ data: [] })),
  );
}

/** The export route, counting its calls (a sure refusal must not spend any). */
function serveExportCounter() {
  const calls = { count: 0 };
  network.use(
    onGet("/api/application/users/{user_id}/export", () => {
      calls.count += 1;
      return json(exportBody());
    }),
  );
  return calls;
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

async function exportSection() {
  return screen.findByRole("region", { name: "Export data" });
}

describe("admin user data export (TASK-0490 AC-04)", () => {
  let blobs: Blob[];
  let downloads: string[];
  beforeEach(() => {
    blobs = [];
    downloads = [];
    vi.spyOn(URL, "createObjectURL").mockImplementation((blob) => {
      blobs.push(blob as Blob);
      return "blob:mock-export";
    });
    vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
      this: HTMLAnchorElement,
    ) {
      downloads.push(this.download);
    });
  });
  afterEach(() => vi.restoreAllMocks());

  it("names the file after the user and the export date", () => {
    expect(adminExportFileName("player", exportBody())).toBe(
      "halvo-account-export-player-2026-12-12.json",
    );
    expect(adminExportFileName("a/../b c", exportBody())).toBe(
      "halvo-account-export-a_.._b_c-2026-12-12.json",
    );
  });

  it("asks for sudo, then saves the export as one JSON file and keeps it out of the cache", async () => {
    signIn();
    serveUserPage();
    serveSudoDialog();
    let attempts = 0;
    network.use(
      onGet("/api/application/users/{user_id}/export", ({ params }) => {
        attempts += 1;
        expect(params.user_id).toBe(USER_ID);
        return attempts === 1 ? problem("sudo_required") : json(exportBody());
      }),
    );
    const { user, queryClient } = renderApp(PAGE);
    const section = await exportSection();
    expect(
      within(section).getByText(/Passwords, keys and other secrets are never part of it/),
    ).toBeVisible();
    // Root sees the IP addresses: no note about hiding them.
    expect(within(section).queryByText(/permission to see IP addresses/)).toBeNull();
    const button = within(section).getByRole("button", { name: "Export data" });
    await user.click(button);
    const dialog = await screen.findByRole("dialog", { name: "Confirm it is you" });
    await user.type(
      await within(dialog).findByLabelText("Password", { selector: "input[type=password]" }),
      "pw",
    );
    await user.click(within(dialog).getByRole("button", { name: "Confirm" }));

    expect(
      await within(section).findByText(
        "The data of player was exported. Keep the file safe: it contains personal data.",
      ),
    ).toBeVisible();
    expect(within(section).queryByText(/hides the IP addresses/)).toBeNull();
    expect(attempts).toBe(2);
    expect(downloads).toEqual(["halvo-account-export-player-2026-12-12.json"]);
    const saved = JSON.parse(await (blobs[0] as Blob).text()) as Schemas["AccountExport"];
    expect(saved.sessions[0]?.ip).toBe(MARKER);
    expect(serializedQueryCache(queryClient)).not.toContain(MARKER);
    expect(JSON.stringify({ ...window.sessionStorage, ...window.localStorage })).not.toContain(
      MARKER,
    );
    expect(button).toHaveFocus();
  });

  it("tells an admin without admin.activity.ips that the IPs are redacted", async () => {
    signIn(makeUser({ id: "usr_01jd000000000000000000000a", root_admin: false }), EXPORTER);
    serveSudo();
    serveUserPage();
    network.use(onGet("/api/application/users/{user_id}/export", () => json(exportBody(true))));
    const { user } = renderApp(PAGE);
    const section = await exportSection();
    // The contract hides session, activity and API-key IPs; allocation addresses stay.
    expect(section).toHaveTextContent(
      "You do not have permission to see IP addresses, so the export hides the IP addresses of sessions, activity and API keys (including their allowlists). Addresses of server allocations in activity events stay.",
    );
    await user.click(within(section).getByRole("button", { name: "Export data" }));
    expect(
      await within(section).findByText(
        "The export hides the IP addresses of sessions, activity and API keys (including their allowlists) because you do not have permission to see them. Addresses of server allocations in activity events stay in the file.",
      ),
    ).toBeVisible();
    const saved = JSON.parse(await (blobs[0] as Blob).text()) as Schemas["AccountExport"];
    expect(saved.ip_redacted).toBe(true);
  });

  it("is not offered without admin.users.export, nor for the own account", async () => {
    signIn(makeUser({ id: "usr_01jd000000000000000000000a", root_admin: false }), [
      { permission: "admin.users.read", scope: ALL },
      { permission: "admin.users.manage", scope: ALL },
    ]);
    serveUserPage();
    const { unmount } = renderApp(PAGE);
    expect(await screen.findByRole("region", { name: "Overview" })).toBeVisible();
    expect(screen.queryByRole("region", { name: "Export data" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Export data" })).toBeNull();
    unmount();

    signIn(makeUser({ id: USER_ID, username: "player" }));
    serveUserPage();
    renderApp(PAGE);
    expect(await screen.findByText(/This is your own account/)).toBeVisible();
    expect(screen.queryByRole("region", { name: "Export data" })).toBeNull();
  });

  it("explains before sudo that an admin who is not root cannot export a root admin", async () => {
    signIn(makeUser({ id: "usr_01jd000000000000000000000a", root_admin: false }), EXPORTER);
    serveUserPage(makeAdminUser({ root_admin: true }));
    serveSudoDialog();
    const calls = serveExportCounter();
    const { user } = renderApp(PAGE);
    const section = await exportSection();
    const button = within(section).getByRole("button", { name: "Export data" });
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(button).toHaveAccessibleDescription(
      "This user is a root admin. Only root admins can export their data.",
    );
    await user.click(button);
    expect(screen.queryByRole("dialog", { name: "Confirm it is you" })).toBeNull();
    expect(calls.count).toBe(0);
    expect(downloads).toEqual([]);
  });

  it.each([
    [
      "a role key the actor lacks",
      EXPORTER,
      [makeRole({ permissions: ["admin.nodes.manage"] })],
      [],
    ],
    [
      "a role key the actor holds on fewer nodes",
      [
        ...EXPORTER,
        { permission: "admin.nodes.read", scope: { all: false, node_ids: [NODE_1] } },
      ] satisfies Grants,
      [
        makeRole({
          permissions: ["admin.nodes.read"],
          nodes: { all: false, node_ids: [NODE_1, NODE_2] },
        }),
      ],
      [],
    ],
    [
      "an implied key the actor lacks",
      [...EXPORTER, { permission: "admin.backups.manage", scope: ALL }] satisfies Grants,
      [makeRole({ permissions: ["admin.backups.manage"] })],
      [],
    ],
    [
      "a server on a node without admin.servers.delete",
      [...EXPORTER, { permission: "admin.servers.read", scope: ALL }] satisfies Grants,
      [],
      [makeAdminServerListItem({ owner_id: USER_ID, node_id: NODE_1 })],
    ],
  ])(
    "explains before sudo a target the actor does not dominate: %s",
    async (_case, grants, roles, servers) => {
      signIn(makeUser({ id: "usr_01jd000000000000000000000a", root_admin: false }), grants);
      serveUserPage(
        makeAdminUser({ roles: roles.map((role) => ({ id: role.id, name: role.name })) }),
        { roles, servers },
      );
      serveSudoDialog();
      const calls = serveExportCounter();
      const { user } = renderApp(PAGE);
      const section = await exportSection();
      const button = within(section).getByRole("button", { name: "Export data" });
      await waitFor(() => expect(button).toHaveAttribute("aria-disabled", "true"));
      expect(button).toHaveAccessibleDescription(
        "You cannot export the data of this user: they hold rights that you do not hold (on some node or server).",
      );
      button.focus();
      await user.keyboard("{Enter}");
      expect(screen.queryByRole("dialog", { name: "Confirm it is you" })).toBeNull();
      expect(calls.count).toBe(0);
      expect(button).toHaveFocus();
    },
  );

  it("offers the export of a target the actor covers on every node", async () => {
    signIn(makeUser({ id: "usr_01jd000000000000000000000a", root_admin: false }), [
      ...EXPORTER,
      { permission: "admin.nodes.manage", scope: { all: false, node_ids: [NODE_1, NODE_2] } },
      // The panel's grants carry the implications (admin.nodes.manage → admin.nodes.read).
      { permission: "admin.nodes.read", scope: { all: false, node_ids: [NODE_1, NODE_2] } },
      { permission: "admin.servers.read", scope: ALL },
      { permission: "admin.servers.delete", scope: { all: false, node_ids: [NODE_1] } },
    ]);
    const role = makeRole({
      permissions: ["admin.nodes.manage"],
      nodes: { all: false, node_ids: [NODE_1] },
    });
    serveUserPage(makeAdminUser({ roles: [{ id: role.id, name: role.name }] }), {
      roles: [role],
      servers: [makeAdminServerListItem({ owner_id: USER_ID, node_id: NODE_1 })],
    });
    serveSudo();
    const calls = serveExportCounter();
    const { user } = renderApp(PAGE);
    const section = await exportSection();
    // The owned server is loaded, so the check saw it.
    expect(await screen.findByRole("link", { name: "Lobby" })).toBeVisible();
    const button = within(section).getByRole("button", { name: "Export data" });
    expect(button).not.toHaveAttribute("aria-disabled", "true");
    await user.click(button);
    expect(await within(section).findByText(/was exported/)).toBeVisible();
    expect(calls.count).toBe(1);
  });

  it.each([
    [
      "target_not_dominated",
      problem("target_not_dominated"),
      "You cannot export the data of player: this user holds rights that you do not hold (on some node or server). Only an admin with at least the same rights can export this user.",
    ],
    [
      "rate_limited with Retry-After",
      problem("rate_limited", { retryAfterSeconds: 1_200 }),
      "You have used your data exports for this hour (at most 5, your own export included). Try again in 20 minutes.",
    ],
    [
      "rate_limited without Retry-After",
      problem("rate_limited"),
      "You have used your data exports for this hour (at most 5, your own export included). Try again later.",
    ],
    ["not_found", problem("not_found"), "This user does not exist (any more). Back to all users"],
    ["not_implemented", problem("not_implemented"), "This is not available on this panel yet."],
  ])("explains %s without a file and keeps the button usable", async (_name, answer, text) => {
    activateLocale("en");
    signIn();
    serveSudo();
    serveUserPage();
    network.use(onGet("/api/application/users/{user_id}/export", () => answer));
    const { user } = renderApp(PAGE);
    const section = await exportSection();
    const button = within(section).getByRole("button", { name: "Export data" });
    await user.click(button);
    const alert = await within(section).findByRole("alert");
    expect(alert).toHaveTextContent(text);
    expect(downloads).toEqual([]);
    expect(button).toBeEnabled();
    expect(button).toHaveFocus();
    if (_name === "not_found") {
      expect(within(alert).getByRole("link", { name: "Back to all users" })).toHaveAttribute(
        "href",
        "/admin/users",
      );
    }
  });

  it("does nothing when the sudo confirmation is cancelled", async () => {
    signIn();
    serveUserPage();
    serveSudoDialog();
    let attempts = 0;
    network.use(
      onGet("/api/application/users/{user_id}/export", () => {
        attempts += 1;
        return problem("sudo_required");
      }),
    );
    const { user } = renderApp(PAGE);
    const section = await exportSection();
    const button = within(section).getByRole("button", { name: "Export data" });
    await user.click(button);
    const dialog = await screen.findByRole("dialog", { name: "Confirm it is you" });
    await user.keyboard("{Escape}");
    expect(dialog).not.toBeInTheDocument();
    expect(attempts).toBe(1);
    expect(downloads).toEqual([]);
    expect(within(section).queryByRole("alert")).toBeNull();
    expect(button).toHaveFocus();
  });

  it("speaks formal German", async () => {
    signIn(makeUser({ id: "usr_01jd000000000000000000000a", root_admin: false }), EXPORTER);
    serveSudo();
    serveUserPage();
    network.use(onGet("/api/application/users/{user_id}/export", () => json(exportBody(true))));
    const { user } = renderApp(PAGE, { locale: "de" });
    const section = await screen.findByRole("region", { name: "Daten exportieren" });
    await user.click(within(section).getByRole("button", { name: "Daten exportieren" }));
    const status = await within(section).findByRole("status");
    expect(await within(status).findByText(/Bewahren Sie die Datei sicher auf/)).toBeVisible();
    expect(section.textContent).not.toMatch(/\b(du|dich|dir|dein\w*)\b/i);
  });

  it("has a text for every error code of exportAdminUser", () => {
    activateLocale("en");
    const codes = operationErrors.exportAdminUser ?? [];
    expect(codes).toContain("target_not_dominated");
    for (const code of codes) expect(problemMessage(i18n, code)).not.toBe("");
  });
});
