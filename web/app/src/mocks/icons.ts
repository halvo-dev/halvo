// MOCK BUILDS AND TESTS ONLY. TASK-0571: the pictures of servers and eggs.
// Fetching never leaves the browser: every address gives the same small
// picture, except one with "blocked" (refused) or "limited" (too many).
import { type HttpHandler, HttpResponse, http } from "msw";
import type { EggRecord, Server } from "@/lib/api";
import { decodeBase64, TINY_PNG } from "@/mocks/admin";
import { type CoreOpsContext, grantsOf, reachable } from "@/mocks/core-ops";
import { json, onDelete, onPost, onPut, problem } from "@/mocks/http";

const MAX_BYTES = 1024 * 1024;

/** PNG, JPEG, GIF or WebP by its first bytes, as the panel does it. */
function isImage(bytes: Uint8Array): boolean {
  const text = String.fromCharCode(...bytes.slice(0, 12));
  return (
    text.startsWith("\u0089PNG") ||
    text.startsWith("\u00ff\u00d8\u00ff") ||
    text.startsWith("GIF8") ||
    (text.startsWith("RIFF") && text.slice(8) === "WEBP")
  );
}

export function createIconHandlers(ctx: CoreOpsContext): HttpHandler[] {
  // Uploaded bytes live as long as the page; after a reload the small picture stands in.
  const uploads = new Map<string, Uint8Array>();
  let last = 0;

  /** A new time for every change, also for two within one second. */
  const stamp = () => {
    last = Math.max(last + 1, Date.parse(ctx.now()));
    return new Date(last).toISOString();
  };
  const refresh = () => {
    for (const server of ctx.servers()) {
      const egg = ctx.eggs().find((candidate) => candidate.id === server.egg_id);
      server.effective_icon_updated_at = server.icon_updated_at ?? egg?.icon_updated_at ?? null;
    }
    ctx.save();
  };
  const store = (owner: EggRecord | Server, bytes?: Uint8Array) => {
    if (bytes === undefined) uploads.delete(owner.id);
    else uploads.set(owner.id, bytes);
    const updated_at = stamp();
    owner.icon_updated_at = updated_at;
    refresh();
    return json({
      content_type: "image/png" as const,
      width: 512,
      height: 512,
      size_bytes: bytes?.length ?? 4096,
      updated_at,
    });
  };
  const upload = async (owner: EggRecord | Server, request: Request) => {
    const bytes = new Uint8Array(await request.arrayBuffer());
    if (bytes.length > MAX_BYTES || !isImage(bytes)) return problem("icon_invalid");
    return store(owner, bytes);
  };
  const fetched = (owner: EggRecord | Server, url: string) => {
    if (url.includes("blocked")) return problem("icon_fetch_failed");
    if (url.includes("limited")) return problem("rate_limited", { retryAfterSeconds: 600 });
    return store(owner);
  };
  const remove = (owner: EggRecord | Server) => {
    uploads.delete(owner.id);
    owner.icon_updated_at = null;
    refresh();
    return new Response(null, { status: 204 });
  };
  const picture = (id: string) =>
    new HttpResponse((uploads.get(id) ?? decodeBase64(TINY_PNG)).slice().buffer, {
      headers: { "Content-Type": "image/png", "X-Content-Type-Options": "nosniff" },
    });

  const egg = (id: string) => {
    if (!ctx.signedIn()) return { refused: problem("unauthorized") };
    if (!ctx.user().root_admin) return { refused: problem("forbidden") };
    const found = ctx.eggs().find((candidate) => candidate.id === id);
    return found === undefined ? { refused: problem("not_found") } : { found };
  };
  const server = (id: string) => {
    if (!ctx.signedIn()) return { refused: problem("unauthorized") };
    const found = reachable(ctx, id);
    if (found === undefined) return { refused: problem("not_found") };
    return grantsOf(ctx, found).includes("server.settings.change_icon")
      ? { found }
      : { refused: problem("forbidden") };
  };

  return [
    http.get("/api/application/eggs/:id/icon", ({ params }) => {
      const { found, refused } = egg(String(params.id));
      if (refused !== undefined) return refused;
      return (found.icon_updated_at ?? null) === null ? problem("not_found") : picture(found.id);
    }),
    onPut("/api/application/eggs/{egg_id}/icon", async ({ params, request }) => {
      const { found, refused } = egg(params.egg_id);
      return refused ?? upload(found, request);
    }),
    onPost("/api/application/eggs/{egg_id}/icon/fetch", async ({ params, request }) => {
      const { found, refused } = egg(params.egg_id);
      return refused ?? fetched(found, (await request.json()).url);
    }),
    onDelete("/api/application/eggs/{egg_id}/icon", ({ params }) => {
      const { found, refused } = egg(params.egg_id);
      return refused ?? remove(found);
    }),
    http.get("/api/client/servers/:id/icon", ({ params }) => {
      if (!ctx.signedIn()) return problem("unauthorized");
      const found = reachable(ctx, String(params.id));
      if (found === undefined || (found.effective_icon_updated_at ?? null) === null) {
        return problem("not_found");
      }
      const own = (found.icon_updated_at ?? null) !== null;
      return picture(own ? found.id : (found.egg_id ?? found.id));
    }),
    onPut("/api/client/servers/{server_id}/icon", async ({ params, request }) => {
      const { found, refused } = server(params.server_id);
      return refused ?? upload(found, request);
    }),
    onPost("/api/client/servers/{server_id}/icon/fetch", async ({ params, request }) => {
      const { found, refused } = server(params.server_id);
      return refused ?? fetched(found, (await request.json()).url);
    }),
    onDelete("/api/client/servers/{server_id}/icon", ({ params }) => {
      const { found, refused } = server(params.server_id);
      return refused ?? remove(found);
    }),
  ];
}
