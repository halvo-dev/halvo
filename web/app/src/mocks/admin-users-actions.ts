// MOCK BUILDS ONLY. TASK-0594: names, external ID, the managed mark, language
// and time zone of the admin users, their keys and linked accounts, the reset
// mail and the suspension of all their servers, as the contract describes them.
// Registered before the user handlers of admin.ts: GET, POST and PATCH run those
// and complete the answer. What is stored here lives in sessionStorage.
import type { Permission } from "@halvo/permissions";
import { getResponse, HttpHandler, HttpResponse, type WebSocketHandler } from "msw";
import type { Schemas } from "@/lib/api";
import type { CoreOpsContext } from "@/mocks/core-ops";
import { json, onDelete, onGet, onPatch, onPost, onPut, problem } from "@/mocks/http";

type AdminUser = Schemas["AdminUser"];
type Extra = Partial<
  Pick<
    AdminUser,
    | "external_id"
    | "is_managed_externally"
    | "first_name"
    | "last_name"
    | "language"
    | "timezone"
    | "has_password"
  >
>;
type ApiKey = Schemas["AdminUserApiKey"];
type SshKey = Schemas["SshKey"];
type LinkedAccount = Schemas["AdminUserIdentity"];

interface State {
  extras: Record<string, Extra>;
  apiKeys: Record<string, ApiKey[]>;
  sshKeys: Record<string, SshKey[]>;
  identities: Record<string, LinkedAccount[]>;
}

const STORE = "halvo-mock-admin-users-actions";
const PLAYER = "usr_01jd0000000000000000000002";
const MANAGED = "usr_01jd0000000000000000000007";
/** admin.ts: holds rights the mock admin lacks. */
const PROTECTED = "usr_01jd0000000000000000000008";
const FIELDS = ["external_id", "is_managed_externally", "first_name", "last_name"] as const;

function apiKey(suffix: string, description: string, over: Partial<ApiKey> = {}): ApiKey {
  return {
    id: `key_01jd00000000000000000000${suffix}`,
    kind: "account",
    description,
    expires_at: null,
    last_used_at: "2026-11-24T07:12:00Z",
    created_at: "2026-10-02T09:00:00Z",
    ...over,
  };
}

function linked(n: number, over: Partial<LinkedAccount>): LinkedAccount {
  return {
    id: `ido_01jd00000000000000000000f${n}`,
    idp_id: `idp_01jd00000000000000000000f${n}`,
    idp_name: "Discord",
    kind: "discord",
    created_at: "2026-10-05T16:20:00Z",
    ...over,
  };
}

function seed(): State {
  return {
    extras: {
      [PLAYER]: {
        first_name: "Alex",
        last_name: "Beispiel",
        language: "de",
        timezone: "Europe/Vienna",
      },
      [MANAGED]: {
        external_id: "whmcs-20417",
        is_managed_externally: true,
        first_name: "Karla-Friederike",
        last_name: "Müller-Lüdenscheidt",
        language: "de",
        timezone: "Europe/Berlin",
        // Signs in with the linked account only.
        has_password: false,
      },
    },
    apiKeys: {
      [PLAYER]: [
        apiKey("d1", "Nächtliche Sicherung"),
        apiKey("d2", "Statistik-Abruf-für-das-Weltenbummler-Netzwerk-im-Rechenzentrum-Nord", {
          expires_at: "2026-11-01T00:00:00Z",
        }),
        apiKey("d3", "", { last_used_at: null }),
      ],
    },
    sshKeys: {
      [PLAYER]: [
        {
          id: "sshk_01jd00000000000000000000e1",
          name: "Laptop",
          type: "ssh-ed25519",
          fingerprint: "SHA256:2qk7x0bYVn8mE4uTqg1WfZlR9sJcD5hPaKtN6oIvLwM",
          created_at: "2026-10-04T18:30:00Z",
        },
        {
          id: "sshk_01jd00000000000000000000e2",
          name: "Arbeitsplatzrechner",
          type: "ssh-rsa",
          fingerprint: "SHA256:Jr3vXy8cQd1nBz5kLm7pHs0tGf4wAe9uRi2oTy6xZqE",
          created_at: "2026-10-09T07:00:00Z",
        },
      ],
    },
    identities: {
      [PLAYER]: [
        linked(1, {}),
        linked(2, {
          idp_name: "Anmeldedienst des Weltenbummler-Netzwerks Rechenzentrum Nord",
          kind: "oidc",
          created_at: "2026-11-12T08:45:00Z",
        }),
      ],
      [MANAGED]: [linked(3, { idp_name: "Kundenkonto", kind: "oidc" })],
    },
  };
}

function load(): State {
  // `?mock=` starts the scenario again, like panel.ts.
  if (new URLSearchParams(window.location.search).has("mock")) return seed();
  const stored = window.sessionStorage.getItem(STORE);
  return stored === null ? seed() : (JSON.parse(stored) as State);
}

export function createUserActionHandlers(
  ctx: CoreOpsContext,
  all: () => readonly (HttpHandler | WebSocketHandler)[],
  can: (permission: Permission) => boolean,
  sudoActive: () => boolean,
): HttpHandler[] {
  const state = load();
  const save = () => window.sessionStorage.setItem(STORE, JSON.stringify(state));

  /** The answer of the handlers after these. */
  async function answer(request: Request): Promise<HttpResponse<never>> {
    const handlers = all();
    const last = own.at(-1);
    const rest = handlers
      .slice(last === undefined ? 0 : handlers.indexOf(last) + 1)
      .filter((handler): handler is HttpHandler => handler instanceof HttpHandler);
    // msw types the answer of a handler list without its body; it is the later handler's own.
    return ((await getResponse(rest, request)) ?? problem("not_found")) as HttpResponse<never>;
  }

  /** The user as admin.ts answers, with what this module knows. */
  async function completed(request: Request): Promise<HttpResponse<never>> {
    const response = await answer(request);
    if (!response.ok) return response;
    const user = (await response.json()) as AdminUser;
    return json({ ...user, ...state.extras[user.id] }, response.status) as HttpResponse<never>;
  }

  /** The common refusals in the order of the panel: sudo, permission, target, dominance. */
  function refusal(userId: string, keys: readonly Permission[], sudo: boolean) {
    if (!ctx.signedIn()) return problem("unauthorized");
    if (sudo && !sudoActive()) return problem("sudo_required");
    if (!keys.every(can) || userId === ctx.user().id) return problem("forbidden");
    const target = ctx.core().users.find((entry) => entry.id === userId);
    if (target === undefined) return problem("not_found");
    if (userId === PROTECTED || (target.root_admin && !ctx.user().root_admin)) {
      return problem("target_not_dominated");
    }
    return undefined;
  }

  /** Another user already has the external ID. */
  function taken(externalId: unknown, userId?: string) {
    return (
      typeof externalId === "string" &&
      Object.entries(state.extras).some(
        ([id, extra]) => id !== userId && extra.external_id === externalId,
      )
    );
  }
  const conflict = () =>
    problem("conflict", { errors: [{ pointer: "/external_id", code: "conflict" }] });

  function store(userId: string, body: Extra & { password?: string }) {
    const next: Extra = { ...state.extras[userId] };
    for (const field of FIELDS) {
      if (body[field] !== undefined) Object.assign(next, { [field]: body[field] });
    }
    if (body.password !== undefined) next.has_password = true;
    state.extras[userId] = next;
    save();
  }

  const own: HttpHandler[] = [
    onGet("/api/application/users/{user_id}", ({ request }) => completed(request)),
    onPost("/api/application/users", async ({ request }) => {
      const body = await request.clone().json();
      if (can("admin.users.manage") && taken(body.external_id)) return conflict();
      const response = await answer(request);
      if (!response.ok) return response;
      const user = (await response.json()) as AdminUser;
      store(user.id, body);
      return json({ ...user, ...state.extras[user.id] }, 201);
    }),
    onPatch("/api/application/users/{user_id}", async ({ params, request }) => {
      const body = await request.clone().json();
      if (can("admin.users.manage") && taken(body.external_id, params.user_id)) return conflict();
      const response = await answer(request);
      if (!response.ok) return response;
      const user = (await response.json()) as AdminUser;
      store(user.id, body);
      return json({ ...user, ...state.extras[user.id] });
    }),
    onPatch("/api/application/users/{user_id}/preferences", async ({ params, request }) => {
      const refused = refusal(params.user_id, ["admin.users.preferences"], false);
      if (refused !== undefined) return refused;
      const body = await request.json();
      state.extras[params.user_id] = { ...state.extras[params.user_id], ...body };
      save();
      const url = new URL(`/api/application/users/${params.user_id}`, window.location.origin);
      return completed(new Request(url));
    }),
    onGet("/api/application/users/{user_id}/api-keys", ({ params }) => {
      const refused = refusal(params.user_id, ["admin.users.api_keys_read"], false);
      if (refused !== undefined) return refused;
      return json({ data: state.apiKeys[params.user_id] ?? [], next_cursor: null });
    }),
    onDelete("/api/application/users/{user_id}/api-keys/{key_id}", ({ params }) => {
      const refused = refusal(params.user_id, ["admin.users.api_keys_delete"], true);
      if (refused !== undefined) return refused;
      const keys = state.apiKeys[params.user_id] ?? [];
      if (!keys.some((key) => key.id === params.key_id)) return problem("not_found");
      state.apiKeys[params.user_id] = keys.filter((key) => key.id !== params.key_id);
      save();
      return new HttpResponse(null, { status: 204 });
    }),
    onGet("/api/application/users/{user_id}/ssh-keys", ({ params }) => {
      const refused = refusal(params.user_id, ["admin.users.ssh_keys_read"], false);
      if (refused !== undefined) return refused;
      return json({ data: state.sshKeys[params.user_id] ?? [] });
    }),
    onDelete("/api/application/users/{user_id}/ssh-keys/{ssh_key_id}", ({ params }) => {
      const refused = refusal(params.user_id, ["admin.users.ssh_keys_delete"], true);
      if (refused !== undefined) return refused;
      const keys = state.sshKeys[params.user_id] ?? [];
      if (!keys.some((key) => key.id === params.ssh_key_id)) return problem("not_found");
      state.sshKeys[params.user_id] = keys.filter((key) => key.id !== params.ssh_key_id);
      save();
      return new HttpResponse(null, { status: 204 });
    }),
    onGet("/api/application/users/{user_id}/identities", ({ params }) => {
      const refused = refusal(params.user_id, ["admin.users.identity_unlink"], false);
      if (refused !== undefined) return refused;
      return json({ data: state.identities[params.user_id] ?? [] });
    }),
    onDelete("/api/application/users/{user_id}/identities/{idp_id}", ({ params }) => {
      const refused = refusal(params.user_id, ["admin.users.identity_unlink"], true);
      if (refused !== undefined) return refused;
      const entries = state.identities[params.user_id] ?? [];
      const rest = entries.filter((entry) => entry.idp_id !== params.idp_id);
      if (rest.length === entries.length) return problem("not_found");
      if (rest.length === 0 && state.extras[params.user_id]?.has_password === false) {
        return problem("identity_last_login_method");
      }
      state.identities[params.user_id] = rest;
      save();
      return new HttpResponse(null, { status: 204 });
    }),
    onPost("/api/application/users/{user_id}/password-reset", ({ params }) => {
      const refused = refusal(params.user_id, ["admin.users.password_reset"], true);
      if (refused !== undefined) return refused;
      const target = ctx.core().users.find((entry) => entry.id === params.user_id);
      if (target?.setup_pending === true) return problem("conflict");
      return new HttpResponse(null, { status: 202 });
    }),
    onPut("/api/application/users/{user_id}/servers/suspension", async ({ params, request }) => {
      const refused = refusal(
        params.user_id,
        ["admin.users.servers_suspension", "admin.servers.suspend"],
        true,
      );
      if (refused !== undefined) return refused;
      const { suspended } = await request.json();
      const servers = ctx
        .servers()
        .filter(
          (server) =>
            server.owner_id === params.user_id && (server.suspended ?? false) !== suspended,
        );
      const busy = servers.find((server) => server.pending_resource_update != null);
      if (busy !== undefined) return problem("server_busy", { detail: `${busy.id}: update` });
      for (const server of servers) {
        server.suspended = suspended;
        if (suspended && server.runtime_state !== "offline") ctx.queuePower(server, "stop");
      }
      ctx.save();
      return new HttpResponse(null, { status: 204 });
    }),
  ];
  return own;
}
