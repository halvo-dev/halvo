// TASK-0594: the actions on another user — language and time zone, API and SSH
// keys, linked accounts, the reset mail, the suspension of all servers — and the
// account fields
// (names, external ID, managed mark).
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { AdminServerListItem, Schemas } from "@/lib/api";
import { LOCALES } from "@/lib/i18n";
import { makeAdminServerListItem, makeUser } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPatch, onPost, onPut, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { makeAuthState, makeMfaStatus, serveAuthState, serveSudo } from "@/test/auth";
import { deferred } from "@/test/deferred";
import { withoutTranslation } from "@/test/languages";
import { server as network } from "@/test/msw";

type AdminUser = Schemas["AdminUser"];
type Grants = NonNullable<Parameters<typeof signIn>[1]>;
type Answer = ReturnType<typeof problem> | Response;

const USER_ID = "usr_01jd0000000000000000000002";
const PAGE = `/admin/users/${USER_ID}`;
const ALL = { all: true, node_ids: [] };
const NOT_DOMINATED = /Only an admin with at least the same rights can change this user/;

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

function apiKey(n: number, overrides: Partial<Schemas["AdminUserApiKey"]> = {}) {
  return {
    id: `key_01jd000000000000000000000${n}`,
    kind: "account" as const,
    description: `Script ${n}`,
    expires_at: null,
    last_used_at: null,
    created_at: "2026-11-24T10:00:00Z",
    ...overrides,
  };
}

function sshKey(n: number, overrides: Partial<Schemas["SshKey"]> = {}): Schemas["SshKey"] {
  return {
    id: `sshk_01jd000000000000000000000${n}`,
    name: `Laptop ${n}`,
    type: "ssh-ed25519",
    fingerprint: `SHA256:fingerprint-${n}`,
    created_at: "2026-11-24T10:00:00Z",
    ...overrides,
  };
}

function linked(n: number, idp_name: string): Schemas["AdminUserIdentity"] {
  return {
    id: `ido_01jd000000000000000000000${n}`,
    idp_id: `idp_01jd000000000000000000000${n}`,
    idp_name,
    kind: "oidc",
    created_at: "2026-11-24T10:00:00Z",
  };
}

function owned(n: number, overrides: Partial<AdminServerListItem> = {}): AdminServerListItem {
  return makeAdminServerListItem({
    id: `srv_01jd000000000000000000000${n}`,
    name: `World ${n}`,
    owner_id: USER_ID,
    suspended: false,
    ...overrides,
  });
}

interface Served {
  user: AdminUser;
  servers: AdminServerListItem[];
  apiKeys: Schemas["AdminUserApiKey"][];
  sshKeys: Schemas["SshKey"][];
  identities: Schemas["AdminUserIdentity"][];
  /** How often the panel was asked for a key list. */
  reads: { api: number; ssh: number };
}

function mailSettings(host: string): { data: Schemas["Setting"][] } {
  const set = host !== "";
  return {
    data: [
      {
        key: "mail.host",
        type: "string",
        value: host,
        has_value: set,
        source: set ? "database" : "default",
        locked: false,
      },
    ],
  };
}

function serve(overrides: Partial<Served> = {}): Served {
  const state: Served = {
    user: makeAdminUser(),
    servers: [owned(1), owned(2), owned(3, { suspended: true })],
    apiKeys: [apiKey(1), apiKey(2), apiKey(3)],
    sshKeys: [sshKey(1), sshKey(2)],
    identities: [linked(1, "Company login"), linked(2, "Forum")],
    reads: { api: 0, ssh: 0 },
    ...overrides,
  };
  network.use(
    onGet("/api/application/users/{user_id}", () => json(state.user)),
    onGet("/api/application/roles", () => json({ data: [], next_cursor: null })),
    onGet("/api/application/servers", () => json({ data: state.servers, next_cursor: null })),
    onGet("/api/application/settings", () => json(mailSettings("smtp.example.com"))),
    onGet("/api/application/users/{user_id}/api-keys", () => {
      state.reads.api += 1;
      return json({ data: state.apiKeys, next_cursor: null });
    }),
    onGet("/api/application/users/{user_id}/ssh-keys", () => {
      state.reads.ssh += 1;
      return json({ data: state.sshKeys });
    }),
    onGet("/api/application/users/{user_id}/identities", () => json({ data: state.identities })),
  );
  return state;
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

async function confirmSudo(user: UserEvent) {
  const dialog = await screen.findByRole("dialog", { name: "Confirm it is you" });
  await user.type(
    await within(dialog).findByLabelText("Password", { selector: "input[type=password]" }),
    "pw",
  );
  await user.click(within(dialog).getByRole("button", { name: "Confirm" }));
}

const region = (name: string) => screen.findByRole("region", { name });

/** Opens a list of keys and returns its section. */
async function openKeys(user: UserEvent, label: "Show API keys" | "Show SSH keys") {
  const section = await region("API and SSH keys");
  await user.click(within(section).getByText(label));
  // jsdom does not send the event of a <details> by itself in every version.
  const details = within(section).getByText(label).closest("details") as HTMLDetailsElement;
  if (!details.open) details.open = true;
  fireEvent(details, new Event("toggle"));
  return section;
}

function roleHolder(...keys: Grants[number]["permission"][]) {
  signIn(
    makeUser({ id: "usr_01jd000000000000000000000a", root_admin: false }),
    keys.map((permission) => ({ permission, scope: ALL })),
  );
}

interface Case {
  name: string;
  /** Up to the open question. */
  ask: (user: UserEvent) => Promise<void>;
  question: string;
  confirm: string;
  answer: (reply: (body: unknown) => Answer) => void;
  success: string;
}

const empty = (status: number) => new Response(null, { status });

const CASES: Case[] = [
  {
    name: "delete an API key",
    ask: async (user) => {
      await openKeys(user, "Show API keys");
      await user.click(await screen.findByRole("button", { name: "Delete API key Script 2" }));
    },
    question: "Delete the API key “Script 2” of player?",
    confirm: "Delete key",
    answer: (reply) =>
      network.use(
        onDelete("/api/application/users/{user_id}/api-keys/{key_id}", ({ params }) => {
          expect(params).toEqual({ user_id: USER_ID, key_id: apiKey(2).id });
          return reply(undefined) as never;
        }),
      ),
    success: "The API key “Script 2” was deleted. player was signed out everywhere.",
  },
  {
    name: "remove an SSH key",
    ask: async (user) => {
      await openKeys(user, "Show SSH keys");
      await user.click(await screen.findByRole("button", { name: "Remove SSH key Laptop 1" }));
    },
    question: "Remove the SSH key “Laptop 1” of player?",
    confirm: "Remove key",
    answer: (reply) =>
      network.use(
        onDelete("/api/application/users/{user_id}/ssh-keys/{ssh_key_id}", ({ params }) => {
          expect(params).toEqual({ user_id: USER_ID, ssh_key_id: sshKey(1).id });
          return reply(undefined) as never;
        }),
      ),
    success: "The SSH key “Laptop 1” was removed. player was signed out everywhere.",
  },
  {
    name: "send the reset mail",
    ask: async (user) => {
      await user.click(
        within(await region("Access")).getByRole("button", { name: "Send reset mail" }),
      );
    },
    question: "Send player a mail to reset the password?",
    confirm: "Send reset mail",
    answer: (reply) =>
      network.use(
        onPost("/api/application/users/{user_id}/password-reset", () => reply(undefined) as never),
      ),
    success: "A mail to reset the password was sent to player@example.com.",
  },
  {
    name: "suspend all servers",
    ask: async (user) => {
      await user.click(await screen.findByRole("button", { name: "Suspend all servers" }));
    },
    question: "Suspend all servers of player?",
    confirm: "Suspend all servers",
    answer: (reply) =>
      network.use(
        onPut("/api/application/users/{user_id}/servers/suspension", async ({ request }) => {
          const body = await request.json();
          expect(body).toEqual({ suspended: true });
          return reply(body) as never;
        }),
      ),
    success: "Every server of player is suspended.",
  },
  {
    name: "unsuspend all servers",
    ask: async (user) => {
      await user.click(await screen.findByRole("button", { name: "Unsuspend all servers" }));
    },
    question: "Unsuspend all servers of player?",
    confirm: "Unsuspend all servers",
    answer: (reply) =>
      network.use(
        onPut("/api/application/users/{user_id}/servers/suspension", async ({ request }) => {
          const body = await request.json();
          expect(body).toEqual({ suspended: false });
          return reply(body) as never;
        }),
      ),
    success: "No server of player is suspended any more. None was started.",
  },
  {
    name: "unlink an account",
    ask: async (user) => {
      await user.click(await screen.findByRole("button", { name: "Unlink Company login" }));
    },
    question: "Unlink Company login from player?",
    confirm: "Unlink",
    answer: (reply) =>
      network.use(
        onDelete("/api/application/users/{user_id}/identities/{idp_id}", ({ params }) => {
          // The provider, not the link: the panel takes no other ID.
          expect(params).toEqual({ user_id: USER_ID, idp_id: linked(1, "").idp_id });
          return reply(undefined) as never;
        }),
      ),
    success: "Company login was unlinked. player was signed out everywhere.",
  },
];

describe("actions on another user (TASK-0594 AC-01)", () => {
  // Task: TASK-0594 AC-01
  it.each(CASES)("$name: asks for sudo once, then says what happened", async (action) => {
    signIn();
    serve();
    serveSudoDialog();
    let calls = 0;
    action.answer(() => {
      calls += 1;
      return calls === 1
        ? problem("sudo_required")
        : empty(action.confirm === "Send reset mail" ? 202 : 204);
    });
    const { user } = renderApp(PAGE);
    await action.ask(user);
    const dialog = await screen.findByRole("alertdialog", { name: action.question });
    expect(calls).toBe(0);
    await user.click(within(dialog).getByRole("button", { name: action.confirm }));
    await confirmSudo(user);
    expect(await screen.findByText(action.success)).toHaveAttribute("role", "status");
    expect(calls).toBe(2);
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    // The focus is on the page, not lost with the closed dialogs.
    await waitFor(() => expect(document.body).not.toHaveFocus());
  });

  // Task: TASK-0594 AC-01
  it.each(CASES)("$name: a refusal stays in the question and changes nothing", async (action) => {
    signIn();
    serve();
    serveSudo();
    const refusals = [problem("target_not_dominated"), problem("forbidden")];
    action.answer(() => refusals.shift() as Answer);
    const { user } = renderApp(PAGE);
    await action.ask(user);
    const dialog = await screen.findByRole("alertdialog", { name: action.question });
    const confirm = within(dialog).getByRole("button", { name: action.confirm });
    await user.click(confirm);
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(NOT_DOMINATED);
    await user.click(confirm);
    await waitFor(() =>
      expect(within(dialog).getByRole("alert")).toHaveTextContent(/permission|right to suspend/),
    );
    expect(within(dialog).getByRole("alert")).not.toHaveTextContent(NOT_DOMINATED);
    expect(screen.queryByText(action.success)).toBeNull();
  });

  // Task: TASK-0594 AC-01
  it("offers each action only with its own permission", async () => {
    roleHolder("admin.users.read", "admin.users.password_reset");
    serve();
    const first = renderApp(PAGE);
    expect(
      within(await region("Access")).getByRole("button", { name: "Send reset mail" }),
    ).toBeVisible();
    expect(screen.queryByRole("region", { name: "API and SSH keys" })).toBeNull();
    expect(screen.queryByRole("region", { name: "Status and deletion" })).toBeNull();
    expect(screen.queryByText("You can view this user but not change them.")).toBeNull();
    first.unmount();

    roleHolder("admin.users.read", "admin.users.api_keys_read");
    const second = renderApp(PAGE);
    await openKeys(second.user, "Show API keys");
    expect(await screen.findByText("Script 1")).toBeVisible();
    expect(screen.queryByRole("button", { name: /Delete API key/ })).toBeNull();
    expect(screen.queryByText("Show SSH keys")).toBeNull();
    expect(screen.getByText("You can view this user but not change them.")).toBeVisible();
    expect(screen.queryByRole("region", { name: "Linked accounts" })).toBeNull();
    second.unmount();

    roleHolder("admin.users.read", "admin.users.identity_unlink");
    const third = renderApp(PAGE);
    expect(await screen.findByRole("button", { name: "Unlink Forum" })).toBeVisible();
    expect(screen.queryByRole("region", { name: "API and SSH keys" })).toBeNull();
    expect(screen.queryByText("You can view this user but not change them.")).toBeNull();
    third.unmount();

    // The suspension also needs the right to suspend servers.
    roleHolder("admin.users.read", "admin.users.servers_suspension");
    renderApp(PAGE);
    expect(await screen.findByText("You can view this user but not change them.")).toBeVisible();
    expect(screen.queryByRole("button", { name: "Suspend all servers" })).toBeNull();
  });

  it.each([
    ["the own account", { id: USER_ID, root_admin: true }, {}, /This is your own account/],
    [
      "a root admin for an admin who is not root",
      { id: "usr_01jd000000000000000000000a", root_admin: false },
      { root_admin: true },
      /Only root admins can change root admins/,
    ],
  ])("offers nothing for %s", async (_name, actor, target, text) => {
    signIn(
      makeUser(actor),
      actor.root_admin
        ? undefined
        : (
            [
              "admin.users.read",
              "admin.users.manage",
              "admin.users.preferences",
              "admin.users.password_reset",
              "admin.users.api_keys_read",
              "admin.users.ssh_keys_read",
              "admin.users.identity_unlink",
              "admin.users.servers_suspension",
              "admin.servers.suspend",
              "admin.servers.read",
            ] as const
          ).map((permission) => ({ permission, scope: ALL })),
    );
    serve({ user: makeAdminUser(target) });
    renderApp(PAGE);
    expect(await screen.findByText(text)).toBeVisible();
    for (const name of [
      "Account",
      "Language and time zone",
      "Access",
      "Linked accounts",
      "API and SSH keys",
      "Status and deletion",
    ]) {
      expect(screen.queryByRole("region", { name })).toBeNull();
    }
  });
});

describe("what a question names (TASK-0594 AC-02)", () => {
  beforeEach(() => {
    signIn();
    serveSudo();
  });

  // Task: TASK-0594 AC-02
  it.each([
    [CASES[0], ["2 other API keys stay.", "player is signed out everywhere at once"]],
    [
      CASES[1],
      ["1 other SSH key stays.", "SHA256:fingerprint-1", "player is signed out everywhere at once"],
    ],
    [
      CASES[3],
      [
        "2 servers are affected: World 1, World 2",
        "1 other server is already suspended and stays so.",
        "Running servers are stopped",
        "Either all servers are changed or none.",
      ],
    ],
    [
      CASES[4],
      [
        "1 server is affected: World 3",
        "This also lifts suspensions that were set for a single server.",
        "no server is started",
      ],
    ],
    [
      CASES[5],
      [
        "player can no longer sign in with Company login, but can link it again",
        "player is signed out everywhere at once",
        "1 other linked account stays.",
      ],
    ],
  ] as [Case, string[]][])("names person, number and consequences: %#", async (action, texts) => {
    serve();
    const { user } = renderApp(PAGE);
    await action.ask(user);
    const dialog = await screen.findByRole("alertdialog", { name: action.question });
    for (const text of texts) expect(dialog).toHaveTextContent(text);
  });

  // Task: TASK-0594 AC-02
  it("counts the servers at the moment of the question and names five at most", async () => {
    const state = serve();
    const { user } = renderApp(PAGE);
    const button = await screen.findByRole("button", { name: "Suspend all servers" });
    state.servers = [1, 2, 3, 4, 5, 6, 7].map((n) => owned(n));
    await user.click(button);
    const dialog = await screen.findByRole("alertdialog", {
      name: "Suspend all servers of player?",
    });
    expect(dialog).toHaveTextContent(
      "7 servers are affected: World 1, World 2, World 3, World 4, World 5 and 2 more",
    );
  });

  // Task: TASK-0594 AC-02
  it("asks nothing when no server is left to change", async () => {
    const state = serve();
    const { user } = renderApp(PAGE);
    const button = await screen.findByRole("button", { name: "Suspend all servers" });
    state.servers = [owned(1, { suspended: true })];
    await user.click(button);
    expect(await screen.findByText("player has no server that is not suspended.")).toBeVisible();
    expect(screen.queryByRole("alertdialog")).toBeNull();
    // The page follows what it just learned.
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: "Suspend all servers" })).toBeNull(),
    );
  });

  // Task: TASK-0594 AC-02
  it("says for a suspension and a deletion how many servers the user has", async () => {
    serve();
    const { user } = renderApp(PAGE);
    const section = await region("Status and deletion");
    await within(section).findByText(/The user still owns 3 servers/);
    await user.click(within(section).getByRole("button", { name: "Suspend user" }));
    const suspend = await screen.findByRole("alertdialog", { name: "Suspend player?" });
    expect(suspend).toHaveTextContent("Their 3 servers keep running.");
    expect(suspend).toHaveTextContent("player is signed out everywhere at once");
    await user.click(within(suspend).getByRole("button", { name: "Cancel" }));
    await user.click(within(section).getByRole("button", { name: "Delete user" }));
    const remove = await screen.findByRole("alertdialog", { name: "Delete player?" });
    expect(remove).toHaveTextContent("The user still owns 3 servers.");
    expect(remove).toHaveTextContent(
      /API keys, SSH keys, passkeys and linked accounts are deleted/,
    );
  });
});

describe("keys of a user (TASK-0594)", () => {
  beforeEach(() => {
    signIn();
    serveSudo();
  });

  it("reads a list only when it is opened, and not again after a removal", async () => {
    const state = serve();
    network.use(
      onDelete("/api/application/users/{user_id}/api-keys/{key_id}", () => empty(204) as never),
    );
    const { user } = renderApp(PAGE);
    await region("API and SSH keys");
    expect(state.reads).toEqual({ api: 0, ssh: 0 });
    await openKeys(user, "Show API keys");
    await user.click(await screen.findByRole("button", { name: "Delete API key Script 2" }));
    await user.click(await screen.findByRole("button", { name: "Delete key" }));
    await waitFor(() => expect(screen.queryByText("Script 2")).toBeNull());
    expect(state.reads).toEqual({ api: 1, ssh: 0 });
    // The next key takes the focus of the removed one.
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Delete API key Script 3" })).toHaveFocus(),
    );
  });

  it("treats a key that is already gone as removed", async () => {
    serve();
    network.use(
      onDelete("/api/application/users/{user_id}/ssh-keys/{ssh_key_id}", () =>
        problem("not_found"),
      ),
    );
    const { user } = renderApp(PAGE);
    await openKeys(user, "Show SSH keys");
    await user.click(await screen.findByRole("button", { name: "Remove SSH key Laptop 1" }));
    await user.click(await screen.findByRole("button", { name: "Remove key" }));
    expect(await screen.findByText("The SSH key “Laptop 1” was already gone.")).toBeVisible();
    expect(screen.queryByRole("button", { name: "Remove SSH key Laptop 1" })).toBeNull();
  });

  it("explains an application key, an expired key and a key without a description", async () => {
    serve({
      apiKeys: [
        apiKey(1, { kind: "application", description: "Billing" }),
        apiKey(2, { description: "", expires_at: "2026-11-25T00:00:00Z" }),
      ],
    });
    const { user } = renderApp(PAGE);
    await openKeys(user, "Show API keys");
    const list = await screen.findByRole("list", { name: "API keys of player" });
    expect(within(list).getByText("Application key")).toBeVisible();
    expect(within(list).getByText("Expired")).toBeVisible();
    expect(within(list).getByText("(no description)")).toBeVisible();
    await user.click(within(list).getByRole("button", { name: "Delete API key Billing" }));
    expect(
      await screen.findByRole("alertdialog", { name: "Delete the API key “Billing” of player?" }),
    ).toHaveTextContent("Scripts and integrations that use it lose their access at once.");
  });

  it("says when there is no key and when a list could not be read", async () => {
    serve({ apiKeys: [] });
    network.use(
      onGet("/api/application/users/{user_id}/ssh-keys", () => problem("target_not_dominated")),
    );
    const { user } = renderApp(PAGE);
    await openKeys(user, "Show API keys");
    expect(await screen.findByText("player has no API key.")).toBeVisible();
    await openKeys(user, "Show SSH keys");
    expect(
      await screen.findByText(
        "Only an admin with at least the same rights can see the keys of this user.",
      ),
    ).toBeVisible();
    // Trying again would change nothing.
    const section = await region("API and SSH keys");
    expect(within(section).queryByRole("button", { name: "Try again" })).toBeNull();
    expect(within(section).queryByRole("button", { name: "Refresh the SSH keys" })).toBeNull();
  });

  // Task: TASK-0594 AC-02
  it.each([
    ["Show API keys", "Refresh the API keys", "api", "Script 9"],
    ["Show SSH keys", "Refresh the SSH keys", "ssh", "Laptop 9"],
  ] as const)(
    "reads an opened list again only after a click: %s",
    async (open, refresh, kind, added) => {
      const state = serve();
      const { user } = renderApp(PAGE);
      await openKeys(user, open);
      const button = await screen.findByRole("button", { name: refresh });
      expect(state.reads[kind]).toBe(1);
      state.apiKeys = [...state.apiKeys, apiKey(9)];
      state.sshKeys = [...state.sshKeys, sshKey(9)];
      await user.click(button);
      expect(await screen.findByText(added)).toBeVisible();
      expect(state.reads[kind]).toBe(2);
      expect(button).toHaveFocus();
    },
  );
});

describe("linked accounts of a user (TASK-0594)", () => {
  beforeEach(() => {
    signIn();
    serveSudo();
  });

  it("takes the account from the list and moves the focus to the next one", async () => {
    serve();
    CASES[5]?.answer(() => empty(204));
    const { user } = renderApp(PAGE);
    await CASES[5]?.ask(user);
    await user.click(await screen.findByRole("button", { name: "Unlink" }));
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: "Unlink Company login" })).toBeNull(),
    );
    await waitFor(() => expect(screen.getByRole("button", { name: "Unlink Forum" })).toHaveFocus());
  });

  it("treats a link that is already gone as removed", async () => {
    serve();
    CASES[5]?.answer(() => problem("not_found"));
    const { user } = renderApp(PAGE);
    await CASES[5]?.ask(user);
    await user.click(await screen.findByRole("button", { name: "Unlink" }));
    expect(
      await screen.findByText("Company login was already unlinked from player."),
    ).toBeVisible();
    expect(screen.queryByRole("button", { name: "Unlink Company login" })).toBeNull();
  });

  // Task: TASK-0594 AC-02
  it("warns before the last link of a user without a password", async () => {
    const state = serve({ identities: [linked(1, "Company login")] });
    const first = renderApp(PAGE);
    await CASES[5]?.ask(first.user);
    const withPassword = await screen.findByRole("alertdialog");
    expect(withPassword).toHaveTextContent("It is the only linked account of this user.");
    expect(withPassword).not.toHaveTextContent("has no password");
    first.unmount();

    state.user = makeAdminUser({ has_password: false });
    const second = renderApp(PAGE);
    await CASES[5]?.ask(second.user);
    expect(await screen.findByRole("alertdialog")).toHaveTextContent(
      "player has no password. Without a passkey the panel refuses this",
    );
  });

  // Task: TASK-0594 AC-01
  it("says what to do when it is the last way to sign in", async () => {
    const text = "This is the last way player can sign in.";
    serve();
    CASES[5]?.answer(() => problem("identity_last_login_method"));
    const refuse = async () => {
      const { user, unmount } = renderApp(PAGE);
      await CASES[5]?.ask(user);
      const dialog = await screen.findByRole("alertdialog");
      await user.click(within(dialog).getByRole("button", { name: "Unlink" }));
      const alert = await within(dialog).findByRole("alert");
      return { alert, unmount };
    };
    const first = await refuse();
    expect(first.alert).toHaveTextContent(`${text} First set a password for them under Account`);
    first.unmount();

    // Who cannot set a password is not sent to a form that is not there.
    roleHolder("admin.users.read", "admin.users.identity_unlink");
    const second = await refuse();
    expect(second.alert).toHaveTextContent(`${text} They need a password, a passkey`);
  });

  it("says when nothing is linked, who may see the list, and when it could not be read", async () => {
    serve({ identities: [] });
    const first = renderApp(PAGE);
    const section = await region("Linked accounts");
    expect(await within(section).findByText("No external account is linked.")).toBeVisible();
    first.unmount();

    network.use(
      onGet("/api/application/users/{user_id}/identities", () => problem("target_not_dominated")),
    );
    const second = renderApp(PAGE);
    expect(
      await screen.findByText(/Only an admin with at least the same rights can see and unlink/),
    ).toBeVisible();
    expect(screen.queryByText("The linked accounts could not be loaded")).toBeNull();
    second.unmount();

    network.use(onGet("/api/application/users/{user_id}/identities", () => problem("internal")));
    renderApp(PAGE);
    expect(await screen.findByText("The linked accounts could not be loaded")).toBeVisible();
  });
});

describe("the reset mail (TASK-0594)", () => {
  beforeEach(() => {
    signIn();
    serveSudo();
  });

  it("is not offered while the account setup is open; the setup mail is", async () => {
    serve({ user: makeAdminUser({ setup_pending: true, has_password: false }) });
    renderApp(PAGE);
    expect(
      within(await region("Account setup")).getByRole("button", { name: "Resend the setup mail" }),
    ).toBeVisible();
    expect(screen.queryByRole("button", { name: "Send reset mail" })).toBeNull();
  });

  it("explains a setup that turned out to be open and then offers the setup mail", async () => {
    const state = serve();
    network.use(
      onPost("/api/application/users/{user_id}/password-reset", () => {
        state.user = makeAdminUser({ setup_pending: true });
        return problem("conflict");
      }),
    );
    const { user } = renderApp(PAGE);
    await CASES[2]?.ask(user);
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Send reset mail" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "player has not finished the account setup. Send the setup mail again instead.",
    );
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    const resend = await screen.findByRole("button", { name: "Resend the setup mail" });
    expect(screen.queryByRole("button", { name: "Send reset mail" })).toBeNull();
    // Its button went away with the row; the focus is on the way on, not lost.
    await waitFor(() => expect(resend).toHaveFocus());
  });

  it("is replaced by the way to the mail settings while no mail server is set up", async () => {
    serve();
    network.use(onGet("/api/application/settings", () => json(mailSettings(""))));
    renderApp(PAGE);
    const access = await region("Access");
    expect(await within(access).findByText(/No mail server is set up/)).toBeVisible();
    expect(within(access).getByRole("link", { name: "Open the mail settings" })).toHaveAttribute(
      "href",
      "/admin/settings/mail",
    );
    expect(within(access).queryByRole("button", { name: "Send reset mail" })).toBeNull();
  });

  it("names the wait after too many mails", async () => {
    serve();
    network.use(
      onPost("/api/application/users/{user_id}/password-reset", () =>
        problem("rate_limited", { retryAfterSeconds: 1200 }),
      ),
    );
    const { user } = renderApp(PAGE);
    await CASES[2]?.ask(user);
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Send reset mail" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "Too many reset mails were requested for this address or by you. Try again in 20 minutes.",
    );
  });
});

describe("the suspension of all servers (TASK-0594)", () => {
  beforeEach(() => {
    signIn();
    serveSudo();
  });

  it.each([
    ["server_transferring", owned(2).id, /No server was changed, because of World 2: /],
    ["server_deleting", owned(2).id, /No server was changed, because of World 2: /],
    [
      "server_busy",
      owned(1).id,
      "No server was changed, because of World 1: A change of its resources is still running. Try again when it has finished.",
    ],
  ] as const)("names the server behind %s", async (code, serverId, text) => {
    serve();
    CASES[3]?.answer(() => problem(code, { detail: `${serverId}: in the way` }));
    const { user } = renderApp(PAGE);
    await CASES[3]?.ask(user);
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Suspend all servers" }));
    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent(text);
    expect(alert).not.toHaveTextContent("srv_");
    expect(alert).not.toHaveTextContent("in the way");
  });

  it("explains a list that changed in the meantime", async () => {
    serve();
    CASES[3]?.answer(() => problem("conflict"));
    const { user } = renderApp(PAGE);
    await CASES[3]?.ask(user);
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Suspend all servers" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "the servers of player changed in the meantime",
    );
  });

  it("offers nothing while the servers are read, and both ways when that failed", async () => {
    serve();
    const answer = deferred();
    network.use(
      onGet("/api/application/servers", async () => {
        await answer.promise;
        return problem("internal");
      }),
    );
    renderApp(PAGE);
    const section = await region("Status and deletion");
    expect(within(section).getByText("Servers of this user")).toBeVisible();
    expect(within(section).queryByRole("button", { name: /all servers/ })).toBeNull();
    answer.resolve();
    expect(
      await within(section).findByRole("button", { name: "Suspend all servers" }),
    ).toBeVisible();
    expect(within(section).getByRole("button", { name: "Unsuspend all servers" })).toBeVisible();
  });

  it("offers nothing for a user without a server and says so", async () => {
    serve({ servers: [] });
    renderApp(PAGE);
    const section = await region("Status and deletion");
    expect(await within(section).findByText("player owns no server.")).toBeVisible();
    expect(within(section).queryByRole("button", { name: /all servers/ })).toBeNull();
  });

  it("says when the servers could not be counted and asks nothing", async () => {
    serve();
    const { user } = renderApp(PAGE);
    const button = await screen.findByRole("button", { name: "Suspend all servers" });
    network.use(onGet("/api/application/servers", () => problem("internal")));
    await user.click(button);
    expect(await screen.findByRole("alert")).toBeVisible();
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(button).toHaveFocus();
  });
});

describe("second factors of a user", () => {
  it("moves the focus to the heading when the button is gone afterwards", async () => {
    signIn();
    serveSudo();
    const state = serve({ user: makeAdminUser({ mfa_enabled: true }) });
    network.use(
      onPost("/api/application/users/{user_id}/mfa/reset", () => {
        state.user = makeAdminUser();
        return empty(204) as never;
      }),
    );
    const { user } = renderApp(PAGE);
    const access = await region("Access");
    await user.click(within(access).getByRole("button", { name: "Reset second factors" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Reset second factors" }));
    expect(
      await within(access).findByText("The second factors of player were removed."),
    ).toBeVisible();
    await waitFor(() =>
      expect(screen.getByRole("heading", { level: 1, name: "player" })).toHaveFocus(),
    );
  });

  it("does not undo what somebody else changed meanwhile", async () => {
    signIn();
    serveSudo();
    const state = serve({ user: makeAdminUser({ mfa_enabled: true }) });
    const answer = deferred();
    let sent = false;
    network.use(
      onPost("/api/application/users/{user_id}/mfa/reset", async () => {
        sent = true;
        await answer.promise;
        return empty(204) as never;
      }),
    );
    const { user, queryClient } = renderApp(PAGE);
    const access = await region("Access");
    await user.click(within(access).getByRole("button", { name: "Reset second factors" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Reset second factors" }));
    await waitFor(() => expect(sent).toBe(true));
    state.user = { ...state.user, first_name: "Augusta" };
    await queryClient.invalidateQueries({ queryKey: ["admin", "users", "detail"] });
    await waitFor(() => expect(screen.getByLabelText("First name")).toHaveValue("Augusta"));
    answer.resolve();
    expect(
      await within(access).findByText("The second factors of player were removed."),
    ).toBeVisible();
    expect(screen.getByLabelText("First name")).toHaveValue("Augusta");
  });
});

describe("language and time zone of a user (TASK-0594 AC-01)", () => {
  beforeEach(() => {
    signIn();
  });

  it("sends only what was changed and needs no sudo", async () => {
    serve({ user: makeAdminUser({ language: "de", timezone: "Europe/Berlin" }) });
    const bodies: unknown[] = [];
    network.use(
      onPatch("/api/application/users/{user_id}/preferences", async ({ request }) => {
        bodies.push(await request.json());
        return json(makeAdminUser({ language: "en", timezone: "Europe/Berlin" }));
      }),
    );
    const { user } = renderApp(PAGE);
    const section = await region("Language and time zone");
    const save = within(section).getByRole("button", { name: "Save language and time zone" });
    await user.click(save);
    expect(await within(section).findByText("Nothing to save: nothing was changed.")).toBeVisible();
    await user.selectOptions(within(section).getByLabelText("Language"), "en");
    await user.click(save);
    expect(
      await within(section).findByText("Language and time zone of player were saved."),
    ).toBeVisible();
    expect(bodies).toEqual([{ language: "en" }]);
  });

  // Task: TASK-0672 AC-01
  it("shows a stored language without translations by its name", async () => {
    withoutTranslation("fr");
    serve({ user: makeAdminUser({ language: "fr", timezone: "Europe/Paris" }) });
    renderApp(PAGE);
    const language = within(await region("Language and time zone")).getByLabelText("Language");
    expect(language).toHaveValue("fr");
    expect(
      within(language)
        .getAllByRole("option")
        .map((option) => option.textContent),
    ).toEqual([
      "English",
      "Deutsch",
      ...Object.values(LOCALES)
        .slice(2)
        .map((name) => `${name} (machine-translated)`),
      "Français (machine-translated)",
    ]);
    expect(within(await region("Overview")).getByText("Français")).toHaveAttribute("lang", "fr");
  });

  // Task: TASK-0693 AC-03
  it("says what the user has not chosen", async () => {
    serve({ user: makeAdminUser({ language: "de" }) });
    renderApp(PAGE);
    const section = await region("Language and time zone");
    const language = within(section).getByLabelText("Language");
    expect(language).toHaveDisplayValue("Deutsch");
    expect(within(language).queryByRole("option", { name: "Not chosen" })).toBeNull();
    expect(language).not.toHaveAccessibleDescription();
    const zone = within(section).getByRole("combobox", { name: "Time zone" });
    expect(zone).toHaveValue("");
    expect(zone).toHaveAccessibleDescription(/nothing was chosen yet/);
    const overview = await region("Overview");
    expect(within(overview).getByText("Deutsch")).toBeVisible();
    expect(within(overview).getByText("Not chosen")).toBeVisible();
  });

  it("starts empty without a choice and offers the languages", async () => {
    serve();
    renderApp(PAGE);
    const section = await region("Language and time zone");
    const language = within(section).getByLabelText("Language");
    expect(language).toHaveDisplayValue("Not chosen");
    expect(language).toHaveAccessibleDescription(/nothing was chosen yet/);
    expect(within(language).getByRole("option", { name: "Deutsch" })).toBeInTheDocument();
    expect(within(await region("Overview")).getAllByText("Not chosen")).toHaveLength(2);
  });

  it.each([
    ["target_not_dominated", NOT_DOMINATED],
    ["forbidden", /permission/],
  ] as const)("explains %s", async (code, text) => {
    serve({ user: makeAdminUser({ language: "de", timezone: "Europe/Berlin" }) });
    network.use(onPatch("/api/application/users/{user_id}/preferences", () => problem(code)));
    const { user } = renderApp(PAGE);
    const section = await region("Language and time zone");
    await user.selectOptions(within(section).getByLabelText("Language"), "en");
    await user.click(within(section).getByRole("button", { name: "Save language and time zone" }));
    expect(await within(section).findByRole("alert")).toHaveTextContent(text);
    expect(within(section).getByLabelText("Language")).toHaveValue("en");
  });

  it("sends no time zone that was taken back", async () => {
    serve();
    const bodies: unknown[] = [];
    network.use(
      onPatch("/api/application/users/{user_id}/preferences", async ({ request }) => {
        bodies.push(await request.json());
        return json(makeAdminUser({ language: "de", timezone: "Europe/Berlin" }));
      }),
    );
    const { user } = renderApp(PAGE);
    const section = await region("Language and time zone");
    const zone = within(section).getByRole("combobox", { name: "Time zone" });
    await user.type(zone, "Europe/Vienna");
    await user.click(await screen.findByRole("option", { name: /Europe\/Vienna/ }));
    expect(zone).toHaveValue("Europe/Vienna");
    await user.clear(zone);
    await user.selectOptions(within(section).getByLabelText("Language"), "de");
    await user.click(within(section).getByRole("button", { name: "Save language and time zone" }));
    expect(
      await within(section).findByText("Language and time zone of player were saved."),
    ).toBeVisible();
    expect(bodies).toEqual([{ language: "de" }]);
    await waitFor(() => expect(zone).toHaveValue("Europe/Berlin"));

    // With a known value an empty field says what stays.
    await user.clear(zone);
    expect(zone).toHaveAccessibleDescription("If you leave this empty, Europe/Berlin stays.");
    await user.click(within(section).getByRole("button", { name: "Save language and time zone" }));
    expect(await within(section).findByText("Nothing to save: nothing was changed.")).toBeVisible();
  });

  it("keeps what is chosen while a save runs", async () => {
    serve({ user: makeAdminUser({ language: "de", timezone: "Europe/Berlin" }) });
    const answer = deferred();
    network.use(
      onPatch("/api/application/users/{user_id}/preferences", async () => {
        await answer.promise;
        return json(makeAdminUser({ language: "en", timezone: "Europe/Berlin" }));
      }),
    );
    const { user } = renderApp(PAGE);
    const section = await region("Language and time zone");
    const language = within(section).getByLabelText("Language");
    await user.selectOptions(language, "en");
    await user.click(within(section).getByRole("button", { name: "Save language and time zone" }));
    await user.selectOptions(language, "de");
    answer.resolve();
    expect(
      await within(section).findByText("Language and time zone of player were saved."),
    ).toBeVisible();
    expect(language).toHaveValue("de");
  });

  it("puts a refused time zone at its field", async () => {
    serve({ user: makeAdminUser({ language: "de", timezone: "Europe/Berlin" }) });
    network.use(
      onPatch("/api/application/users/{user_id}/preferences", () =>
        problem("validation_failed", {
          errors: [{ pointer: "/timezone", code: "validation_failed" }],
        }),
      ),
    );
    const { user } = renderApp(PAGE);
    const section = await region("Language and time zone");
    await user.selectOptions(within(section).getByLabelText("Language"), "en");
    await user.click(within(section).getByRole("button", { name: "Save language and time zone" }));
    const zone = within(section).getByRole("combobox", { name: "Time zone" });
    await waitFor(() => expect(zone).toHaveFocus());
    expect(zone).toHaveAccessibleDescription("The panel does not know this time zone.");
  });
});

describe("the roles of a user", () => {
  const role = (n: number): Schemas["Role"] => ({
    id: `rol_01jd000000000000000000000${n}`,
    name: `Role ${n}`,
    description: "",
    permissions: [],
    nodes: ALL,
    user_count: 0,
    created_at: "2026-11-23T09:00:00Z",
  });
  const held = (...numbers: number[]) => numbers.map(role).map(({ id, name }) => ({ id, name }));

  function serveRoles(...numbers: number[]) {
    signIn();
    const state = serve({ user: makeAdminUser({ roles: held(...numbers) }) });
    const bodies: AdminUser["roles"][number]["id"][][] = [];
    network.use(
      onGet("/api/application/roles", () =>
        json({ data: [role(1), role(2), role(3)], next_cursor: null }),
      ),
      onPatch("/api/application/users/{user_id}", async ({ request }) => {
        const ids = (await request.json()).role_ids ?? [];
        bodies.push([...ids].sort());
        state.user = {
          ...state.user,
          roles: [1, 2, 3].map(role).filter(({ id }) => ids.includes(id)),
        };
        return json(state.user);
      }),
    );
    return { state, bodies };
  }

  it("adds and removes only what the admin changed", async () => {
    const { state, bodies } = serveRoles(1);
    const { user, queryClient } = renderApp(PAGE);
    const form = await screen.findByRole("form", { name: "Roles" });
    const box = (n: number) =>
      within(form).findByRole("checkbox", { name: new RegExp(`Role ${n}`) });
    await user.click(await box(3));
    // Ticked and taken back is no change either.
    await user.click(await box(2));
    await user.click(await box(2));
    // Another admin gives the user a second role.
    state.user = { ...state.user, roles: held(1, 2) };
    await queryClient.invalidateQueries({ queryKey: ["admin", "users"] });
    await waitFor(async () => expect(await box(2)).toBeChecked());
    await user.click(within(form).getByRole("button", { name: "Save roles" }));
    expect(await within(form).findByText("The roles of player were saved.")).toBeVisible();
    expect(bodies).toEqual([[role(1).id, role(2).id, role(3).id]]);
  });

  it("keeps a tick that is set while a save runs", async () => {
    const { state } = serveRoles(1);
    const answer = deferred();
    network.use(
      onPatch("/api/application/users/{user_id}", async () => {
        await answer.promise;
        return json({ ...state.user, roles: held(1, 2) });
      }),
    );
    const { user } = renderApp(PAGE);
    const form = await screen.findByRole("form", { name: "Roles" });
    const box = (n: number) =>
      within(form).findByRole("checkbox", { name: new RegExp(`Role ${n}`) });
    await user.click(await box(2));
    await user.click(within(form).getByRole("button", { name: "Save roles" }));
    await user.click(await box(3));
    answer.resolve();
    expect(await within(form).findByText("The roles of player were saved.")).toBeVisible();
    expect(await box(2)).toBeChecked();
    expect(await box(3)).toBeChecked();
  });
});

describe("servers on nodes the admin cannot see (TASK-0594 AC-02)", () => {
  function nodeAdmin() {
    const scope = { all: false, node_ids: ["nod_01jd0000000000000000000001"] };
    signIn(makeUser({ id: "usr_01jd000000000000000000000a", root_admin: false }), [
      { permission: "admin.users.read", scope: ALL },
      { permission: "admin.users.manage", scope: ALL },
      { permission: "admin.users.servers_suspension", scope: ALL },
      { permission: "admin.servers.suspend", scope: ALL },
      { permission: "admin.servers.read", scope },
    ]);
    serveSudo();
  }

  it("does not say that the user has none", async () => {
    nodeAdmin();
    serve({ servers: [] });
    const { user } = renderApp(PAGE);
    const servers = await region("Owned servers");
    expect(
      await within(servers).findByText(
        "player owns no server on the nodes you can see. There may be others.",
      ),
    ).toBeVisible();
    const section = await region("Status and deletion");
    expect(within(section).queryByText("player owns no server.")).toBeNull();
    await user.click(within(section).getByRole("button", { name: "Delete user" }));
    const remove = await screen.findByRole("alertdialog", { name: "Delete player?" });
    expect(remove).not.toHaveTextContent("The user owns no server.");
    expect(remove).toHaveTextContent("A user who still owns servers cannot be deleted");
    await user.click(within(remove).getByRole("button", { name: "Cancel" }));
    await user.click(within(section).getByRole("button", { name: "Suspend all servers" }));
    const suspend = await screen.findByRole("alertdialog", {
      name: "Suspend all servers of player?",
    });
    expect(suspend).toHaveTextContent(
      "Every server of the user is affected, also on nodes you cannot see.",
    );
  });

  it("does not call the servers it can see all of them", async () => {
    nodeAdmin();
    serve();
    const { user } = renderApp(PAGE);
    const servers = await region("Owned servers");
    expect(
      await within(servers).findByText("3 servers on the nodes you can see. There may be others."),
    ).toBeVisible();
    const section = await region("Status and deletion");
    expect(within(section).queryByText(/still owns 3 servers/)).toBeNull();
    await user.click(within(section).getByRole("button", { name: "Suspend user" }));
    const suspend = await screen.findByRole("alertdialog", { name: "Suspend player?" });
    expect(suspend).toHaveTextContent("Their servers keep running.");
    await user.click(within(suspend).getByRole("button", { name: "Cancel" }));
    await user.click(within(section).getByRole("button", { name: "Suspend all servers" }));
    expect(
      await screen.findByRole("alertdialog", { name: "Suspend all servers of player?" }),
    ).toHaveTextContent("also on nodes you cannot see. You can see 2: World 1, World 2");
  });
});

describe("the account form (TASK-0594)", () => {
  const MANAGED = {
    is_managed_externally: true,
    external_id: "whmcs-17",
    first_name: "Ada",
    last_name: "Lovelace",
  };
  beforeEach(() => signIn());

  /** The PATCH bodies; the answer is the user with them applied. */
  function servePatch(state: Served) {
    const bodies: Record<string, unknown>[] = [];
    network.use(
      onPatch("/api/application/users/{user_id}", async ({ request }) => {
        const body = (await request.json()) as Record<string, unknown>;
        bodies.push(body);
        state.user = { ...state.user, ...body };
        return json(state.user);
      }),
    );
    return bodies;
  }

  it("shows who manages an account, locks its values and says why", async () => {
    const state = serve({ user: makeAdminUser(MANAGED) });
    const bodies = servePatch(state);
    const { user } = renderApp(PAGE);
    expect(await screen.findByText("Managed externally")).toBeVisible();
    const overview = await region("Overview");
    expect(overview).toHaveTextContent("Ada Lovelace");
    expect(overview).toHaveTextContent("whmcs-17");
    const form = screen.getByRole("form", { name: "Account" });
    const labels = ["Username", "Email address", "First name", "Last name", "External ID"];
    for (const label of labels) {
      const field = within(form).getByLabelText(label);
      expect(field).toHaveAttribute("readonly");
      expect(field).toHaveAccessibleDescription(
        /Another system manages this account under the external ID whmcs-17\. It sets the fields below/,
      );
    }
    // Unlocked on purpose, then changed.
    await user.click(within(form).getByRole("checkbox", { name: "Managed by another system" }));
    for (const label of labels) {
      expect(within(form).getByLabelText(label)).not.toHaveAttribute("readonly");
    }
    await user.clear(within(form).getByLabelText("External ID"));
    await user.click(within(form).getByRole("button", { name: "Save account" }));
    expect(await within(form).findByText("The account of player was saved.")).toBeVisible();
    expect(bodies).toEqual([{ external_id: null, is_managed_externally: false }]);
  });

  it("takes an edit back when the account is locked again", async () => {
    serve({ user: makeAdminUser(MANAGED) });
    const { user } = renderApp(PAGE);
    const form = await screen.findByRole("form", { name: "Account" });
    const managed = within(form).getByRole("checkbox", { name: "Managed by another system" });
    await user.click(managed);
    await user.type(within(form).getByLabelText("Last name"), "-King");
    await user.click(managed);
    expect(within(form).getByLabelText("Last name")).toHaveValue("Lovelace");
    await user.click(within(form).getByRole("button", { name: "Save account" }));
    expect(await within(form).findByText("Nothing to save: nothing was changed.")).toBeVisible();
  });

  it("follows a newer reading but keeps an edit, and locks an account that was taken over", async () => {
    const state = serve({ user: makeAdminUser({ first_name: "Ada" }) });
    const bodies = servePatch(state);
    const { user, queryClient } = renderApp(PAGE);
    const form = await screen.findByRole("form", { name: "Account" });
    await user.type(within(form).getByLabelText("Last name"), "King");
    state.user = { ...state.user, first_name: "Augusta" };
    await queryClient.invalidateQueries({ queryKey: ["admin", "users"] });
    await waitFor(() => expect(within(form).getByLabelText("First name")).toHaveValue("Augusta"));
    expect(within(form).getByLabelText("Last name")).toHaveValue("King");

    state.user = { ...state.user, is_managed_externally: true, last_name: "Lovelace" };
    await queryClient.invalidateQueries({ queryKey: ["admin", "users"] });
    await waitFor(() =>
      expect(within(form).getByLabelText("Last name")).toHaveAttribute("readonly"),
    );
    expect(within(form).getByLabelText("Last name")).toHaveValue("Lovelace");
    await user.click(within(form).getByRole("button", { name: "Save account" }));
    expect(await within(form).findByText("Nothing to save: nothing was changed.")).toBeVisible();
    expect(bodies).toEqual([]);
  });

  it("does not send a name with spaces at its ends that nobody touched", async () => {
    const state = serve({ user: makeAdminUser({ first_name: " Ada ", last_name: "King" }) });
    const bodies = servePatch(state);
    const { user } = renderApp(PAGE);
    const form = await screen.findByRole("form", { name: "Account" });
    await user.type(within(form).getByLabelText("Last name"), "sley");
    await user.click(within(form).getByRole("button", { name: "Save account" }));
    expect(await within(form).findByText("The account of player was saved.")).toBeVisible();
    expect(bodies).toEqual([{ last_name: "Kingsley" }]);
  });

  it("keeps what is typed while a save runs", async () => {
    const state = serve({ user: makeAdminUser({ first_name: "Ada" }) });
    const answer = deferred();
    network.use(
      onPatch("/api/application/users/{user_id}", async ({ request }) => {
        const body = (await request.json()) as Partial<AdminUser>;
        await answer.promise;
        state.user = { ...state.user, ...body };
        return json(state.user);
      }),
    );
    const { user } = renderApp(PAGE);
    const form = await screen.findByRole("form", { name: "Account" });
    const first = within(form).getByLabelText("First name");
    const last = within(form).getByLabelText("Last name");
    await user.type(first, "!");
    await user.click(within(form).getByRole("button", { name: "Save account" }));
    // Back to the value from before the save, and a field that was not sent.
    await user.type(first, "{Backspace}");
    await user.type(last, "King");
    answer.resolve();
    expect(await within(form).findByText("The account of player was saved.")).toBeVisible();
    expect(state.user.first_name).toBe("Ada!");
    expect(first).toHaveValue("Ada");
    expect(last).toHaveValue("King");
  });

  it("forgets the tick for a confirmed address when its box goes away", async () => {
    const state = serve({ user: makeAdminUser({ email_verified: false }) });
    const { user, queryClient } = renderApp(PAGE);
    const form = await screen.findByRole("form", { name: "Account" });
    const box = () =>
      within(form).queryByRole("checkbox", { name: /Mark the email address as confirmed/ });
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    await user.click(box() as HTMLElement);
    await user.click(screen.getByRole("link", { name: "All users" }));
    expect(confirm).toHaveBeenCalledTimes(1);
    state.user = { ...state.user, email_verified: true };
    await queryClient.invalidateQueries({ queryKey: ["admin", "users"] });
    await waitFor(() => expect(box()).toBeNull());
    state.user = { ...state.user, email_verified: false };
    await queryClient.invalidateQueries({ queryKey: ["admin", "users"] });
    await waitFor(() => expect(box()).not.toBeNull());
    expect(box()).not.toBeChecked();
    await user.click(screen.getByRole("link", { name: "All users" }));
    expect(await screen.findByRole("heading", { level: 1, name: "Users" })).toBeVisible();
    expect(confirm).toHaveBeenCalledTimes(1);
    confirm.mockRestore();
  });

  it("reads the user again after a refused save, because some fields may be stored", async () => {
    const state = serve({ user: makeAdminUser({ first_name: "Ada" }) });
    const bodies: unknown[] = [];
    network.use(
      onPatch("/api/application/users/{user_id}", async ({ request }) => {
        bodies.push(await request.json());
        if (bodies.length > 1) return json(state.user);
        state.user = { ...state.user, first_name: "Augusta" };
        return problem("conflict", { errors: [{ pointer: "/external_id", code: "conflict" }] });
      }),
    );
    const { user } = renderApp(PAGE);
    const form = await screen.findByRole("form", { name: "Account" });
    const first = within(form).getByLabelText("First name");
    await user.clear(first);
    await user.type(first, "Augusta");
    await user.type(within(form).getByLabelText("External ID"), "whmcs-17");
    const save = within(form).getByRole("button", { name: "Save account" });
    await user.click(save);
    expect(await within(form).findByText("The account was not saved.")).toBeVisible();
    await waitFor(async () => expect(await region("Overview")).toHaveTextContent("Augusta"));
    await waitFor(() => expect(save).not.toHaveAttribute("aria-disabled"));
    await user.click(save);
    await waitFor(() => expect(bodies).toHaveLength(2));
    expect(bodies[1]).toEqual({ external_id: "whmcs-17" });
  });

  it("keeps the form when the user cannot be read again either", async () => {
    serve({ user: makeAdminUser({ first_name: "Ada" }) });
    const { user } = renderApp(PAGE);
    const form = await screen.findByRole("form", { name: "Account" });
    await user.type(within(form).getByLabelText("Last name"), "King");
    network.use(
      onPatch("/api/application/users/{user_id}", () => problem("internal")),
      onGet("/api/application/users/{user_id}", () => problem("internal")),
    );
    const save = within(form).getByRole("button", { name: "Save account" });
    await user.click(save);
    expect(await within(form).findByRole("alert")).toBeVisible();
    await waitFor(() => expect(save).not.toHaveAttribute("aria-disabled"));
    expect(within(form).getByLabelText("Last name")).toHaveValue("King");
  });

  it("saves names and external ID and marks a wrong or taken one", async () => {
    const state = serve();
    const { user } = renderApp(PAGE);
    const form = await screen.findByRole("form", { name: "Account" });
    const externalId = within(form).getByLabelText("External ID");
    const save = within(form).getByRole("button", { name: "Save account" });
    await user.type(externalId, "with space");
    await user.type(within(form).getByLabelText("First name"), "x".repeat(65));
    await user.click(save);
    expect(within(form).getByLabelText("First name")).toHaveFocus();
    expect(externalId).toHaveAccessibleDescription(/Use at most 64 letters, digits/);

    await user.clear(within(form).getByLabelText("First name"));
    await user.type(within(form).getByLabelText("First name"), "Ada");
    await user.clear(externalId);
    await user.type(externalId, "crm:17");
    network.use(
      onPatch("/api/application/users/{user_id}", () =>
        problem("conflict", { errors: [{ pointer: "/external_id", code: "conflict" }] }),
      ),
    );
    await user.click(save);
    await waitFor(() => expect(externalId).toHaveFocus());
    expect(externalId).toHaveAccessibleDescription(
      /This external ID is already used by another user\./,
    );
    expect(within(form).getByLabelText("Username")).not.toHaveAccessibleDescription(/already used/);

    const bodies = servePatch(state);
    await user.click(save);
    expect(await within(form).findByText("The account of player was saved.")).toBeVisible();
    expect(bodies).toEqual([{ first_name: "Ada", external_id: "crm:17" }]);
  });

  it("creates a user with the same fields and opens them for a refused one", async () => {
    serve();
    const bodies: unknown[] = [];
    network.use(
      onPost("/api/application/users", async ({ request }) => {
        bodies.push(await request.json());
        return bodies.length === 1
          ? problem("conflict", { errors: [{ pointer: "/external_id", code: "conflict" }] })
          : json(makeAdminUser(), 201);
      }),
    );
    const { user } = renderApp("/admin/users/new");
    await user.type(await screen.findByLabelText("Username"), "player");
    await user.type(screen.getByLabelText("Email address"), "player@example.com");
    const line = screen.getByText("Name and external ID (optional)");
    const details = line.closest("details") as HTMLDetailsElement;
    expect(details.open).toBe(false);
    await user.click(line);
    await user.type(screen.getByLabelText("First name"), "Ada");
    await user.type(screen.getByLabelText("External ID"), "crm:17");
    await user.click(screen.getByRole("checkbox", { name: "Managed by another system" }));
    await user.click(line);
    await user.click(screen.getByRole("button", { name: "Create user" }));
    await waitFor(() => expect(screen.getByLabelText("External ID")).toHaveFocus());
    expect(details.open).toBe(true);
    expect(screen.getByLabelText("External ID")).toHaveAccessibleDescription(
      /already used by another user/,
    );
    expect(bodies).toEqual([
      {
        username: "player",
        email: "player@example.com",
        first_name: "Ada",
        external_id: "crm:17",
        is_managed_externally: true,
      },
    ]);
  });
});
