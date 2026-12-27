// MOCK BUILDS ONLY. TASK-0601: pictures of accounts and the sign-in with
// Facebook, X and Bitbucket as the panel answers them once TASK-0547 and
// TASK-0548 are there. `avatars` is the `servers` seed with uploads on and an
// `avatar_url` on some accounts, one of them with a picture that is gone (404);
// an uploaded or removed picture lives as long as the page;
// `login-providers` is the signed-out login page with the new providers.
// Every other scenario answers like a panel without them: no `avatar_url`.
// Registered after the account handlers of account-preferences-parity.ts and
// before the handlers whose answers these complete.
import { getResponse, HttpHandler, HttpResponse, http, type WebSocketHandler } from "msw";
import cabin from "@/assets/alpenglow/tile-cabin.webp?inline";
import meadow from "@/assets/alpenglow/tile-meadow.webp?inline";
import type { Account, OAuthProvider, Schemas } from "@/lib/api";
import { json, onDelete, onGet, onPut, problem } from "@/mocks/http";

const picture = (digit: number, version: string) =>
  `/api/client/avatars/avt_${String(digit).padStart(26, "0")}?v=${version}`;

const ADMIN = picture(1, "0a1b2c3d");
const PLAYER = picture(2, "4e5f6a7b");
const GONE = picture(3, "8c9d0e1f");

/** The picture of an account or a membership; the others have none. */
const PICTURES: Readonly<Record<string, string>> = {
  usr_01jd0000000000000000000001: ADMIN,
  owner: ADMIN,
  usr_01jd0000000000000000000002: PLAYER,
  sub_01jd0000000000000000000001: PLAYER,
  sub_01jd0000000000000000000002: GONE,
};
/** Data URLs: the shipped sources never call `fetch` themselves (AGENTS.md §8). */
const FILES: Readonly<Record<string, string>> = { [ADMIN]: cabin, [PLAYER]: meadow };

export const MOCK_LOGIN_PROVIDERS: OAuthProvider[] = [
  { id: "idp_01jd0000000000000000000011", kind: "facebook", name: "Facebook" },
  { id: "idp_01jd0000000000000000000012", kind: "x", name: "X" },
  { id: "idp_01jd0000000000000000000013", kind: "bitbucket", name: "Bitbucket" },
];

const MAX_BYTES = 1024 * 1024;
/** The first bytes of PNG, JPEG, GIF and WebP (RIFF); the panel reads the whole picture. */
const SIGNATURES = ["\u0089PNG", "\u00ff\u00d8\u00ff", "GIF8", "RIFF"];

export function createAvatarProviderHandlers(
  scenario: () => string,
  all: () => readonly (HttpHandler | WebSocketHandler)[],
): HttpHandler[] {
  const pictures: Record<string, string | null> = { ...PICTURES };
  let uploads = 0;
  let uploadedFile: Uint8Array | undefined;
  const pictureOf = (id: string | null) => (id === null ? null : (pictures[id] ?? null));
  /** The own membership and the own account show one picture. */
  const setOwn = (address: string | null) => {
    pictures.usr_01jd0000000000000000000001 = address;
    pictures.owner = address;
  };

  /** The answer of the handlers after these, completed in the `avatars` scenario. */
  async function completed<T extends object>(request: Request, complete: (body: T) => T) {
    const handlers = all();
    const last = own.at(-1);
    const rest = handlers
      .slice(last === undefined ? 0 : handlers.indexOf(last) + 1)
      .filter((handler): handler is HttpHandler => handler instanceof HttpHandler);
    const response = (await getResponse(rest, request)) ?? problem("not_found");
    // msw types the answer of a handler list without its body; it is the later handler's own.
    if (scenario() !== "avatars" || !response.ok) return response as HttpResponse<never>;
    return json(complete((await response.json()) as T)) as HttpResponse<never>;
  }

  type Events = { data: { actor: { id: string | null } }[] };
  const events = (body: Events): Events => ({
    ...body,
    data: body.data.map((event) => ({
      ...event,
      actor: { ...event.actor, avatar_url: pictureOf(event.actor.id) },
    })),
  });

  const own: HttpHandler[] = [
    onGet("/api/client/account", ({ request }) =>
      completed<Account>(request, (body) => ({
        ...body,
        avatar_url: pictureOf(body.id),
        avatar_upload_enabled: true,
        has_uploaded_avatar: pictureOf(body.id) !== null,
      })),
    ),
    onPut("/api/client/account/avatar", async ({ request }) => {
      if (scenario() !== "avatars") return problem("integration_disabled");
      const bytes = new Uint8Array(await request.arrayBuffer());
      const start = String.fromCharCode(...bytes.slice(0, 4));
      if (bytes.length > MAX_BYTES || !SIGNATURES.some((signature) => start.startsWith(signature)))
        return problem("avatar_invalid");
      uploads += 1;
      uploadedFile = bytes;
      const avatar_url = picture(1, String(uploads).padStart(8, "0"));
      setOwn(avatar_url);
      return json({ avatar_url });
    }),
    onDelete("/api/client/account/avatar", () => {
      if (scenario() === "avatars") setOwn(null);
      return new HttpResponse(null, { status: 204 });
    }),
    onGet("/api/application/users", ({ request }) =>
      completed<{ data: Schemas["UserDirectoryEntry"][]; next_cursor: string | null }>(
        request,
        (body) => ({
          ...body,
          data: body.data.map((user) => ({ ...user, avatar_url: pictureOf(user.id) })),
        }),
      ),
    ),
    onDelete("/api/application/users/{user_id}/avatar", ({ params }) => {
      if (scenario() === "avatars") pictures[params.user_id] = null;
      return new HttpResponse(null, { status: 204 });
    }),
    onGet("/api/application/users/{user_id}", ({ request }) =>
      completed<Schemas["AdminUser"]>(request, (body) => ({
        ...body,
        avatar_url: pictureOf(body.id),
        has_uploaded_avatar: pictureOf(body.id) !== null,
      })),
    ),
    onGet("/api/client/servers/{server_id}/subusers", ({ request }) =>
      completed<{ data: Schemas["Subuser"][] }>(request, (body) => ({
        ...body,
        data: body.data.map((subuser) => ({ ...subuser, avatar_url: pictureOf(subuser.id) })),
      })),
    ),
    onGet("/api/client/servers/{server_id}/activity", ({ request }) => completed(request, events)),
    onGet("/api/client/account/activity", ({ request }) => completed(request, events)),
    onGet("/api/application/activity", ({ request }) => completed(request, events)),
    http.get("/api/client/avatars/:id", ({ request }) => {
      const { pathname, search } = new URL(request.url);
      if (uploadedFile !== undefined && `${pathname}${search}` === pictureOf("owner")) {
        return new HttpResponse(uploadedFile.slice().buffer, {
          headers: { "Content-Type": "image/png", "X-Content-Type-Options": "nosniff" },
        });
      }
      const file = scenario() === "avatars" ? FILES[`${pathname}${search}`] : undefined;
      if (file === undefined) return problem("not_found");
      const bytes = Uint8Array.from(atob(file.slice(file.indexOf(",") + 1)), (char) =>
        char.charCodeAt(0),
      );
      return new HttpResponse(bytes, {
        headers: { "Content-Type": "image/webp", "X-Content-Type-Options": "nosniff" },
      });
    }),
    onGet("/api/client/auth/oauth/providers", ({ request }) =>
      scenario() === "avatars" || scenario() === "login-providers"
        ? json({ data: MOCK_LOGIN_PROVIDERS })
        : completed<{ data: OAuthProvider[] }>(request, (body) => body),
    ),
  ];
  return own;
}
