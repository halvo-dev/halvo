// TASK-0571: the pictures of servers and eggs. The panel checks every image,
// stores it again as PNG and serves only that copy; the app never shows a
// picked file or a foreign address itself (CSP `img-src 'self'`).
import { api, type Schemas, unwrap } from "@/lib/api";

export type IconInfo = Schemas["IconInfo"];

/** Whose picture: an egg's (every server of it shows it) or one server's own. */
export interface IconTarget {
  kind: "egg" | "server";
  id: string;
}

export const ICON_MAX_BYTES = 1024 * 1024;
export const ICON_TYPES: readonly string[] = ["image/png", "image/jpeg", "image/webp", "image/gif"];

/**
 * The address of a stored picture, undefined without one. `updatedAt` makes it
 * a new address after a change, so the browser does not keep the old picture.
 */
export function iconSrc(
  target: IconTarget,
  updatedAt: string | null | undefined,
): string | undefined {
  if (updatedAt === null || updatedAt === undefined) return undefined;
  const base =
    target.kind === "egg"
      ? `/api/application/eggs/${encodeURIComponent(target.id)}/icon`
      : `/api/client/servers/${encodeURIComponent(target.id)}/icon`;
  return `${base}?v=${encodeURIComponent(updatedAt)}`;
}

/**
 * The picture a server shows: its own, else its egg's; undefined without
 * either, and while the server is suspended: the panel refuses it then.
 */
export function serverIconSrc(server: {
  id: string;
  effective_icon_updated_at?: string | null | undefined;
  suspended?: boolean | undefined;
}): string | undefined {
  if (server.suspended === true) return undefined;
  return iconSrc({ kind: "server", id: server.id }, server.effective_icon_updated_at);
}

/** A check before the upload; the panel decides from the bytes, never from the type or name. */
export function iconFileProblem(file: Pick<File, "size" | "type">): "type" | "size" | undefined {
  if (!ICON_TYPES.includes(file.type)) return "type";
  if (file.size > ICON_MAX_BYTES) return "size";
  return undefined;
}

export function uploadIcon(target: IconTarget, file: Blob): Promise<IconInfo> {
  // The contract body is the raw image; the typed placeholder is replaced by the file itself.
  const raw = {
    body: "",
    bodySerializer: () => file,
    headers: { "Content-Type": "application/octet-stream" },
  };
  return target.kind === "egg"
    ? unwrap(
        api.PUT("/api/application/eggs/{egg_id}/icon", {
          params: { path: { egg_id: target.id } },
          ...raw,
        }),
      )
    : unwrap(
        api.PUT("/api/client/servers/{server_id}/icon", {
          params: { path: { server_id: target.id } },
          ...raw,
        }),
      );
}

/** The panel downloads the picture once and stores its own copy. */
export function fetchIcon(target: IconTarget, url: string): Promise<IconInfo> {
  return target.kind === "egg"
    ? unwrap(
        api.POST("/api/application/eggs/{egg_id}/icon/fetch", {
          params: { path: { egg_id: target.id } },
          body: { url },
        }),
      )
    : unwrap(
        api.POST("/api/client/servers/{server_id}/icon/fetch", {
          params: { path: { server_id: target.id } },
          body: { url },
        }),
      );
}

export async function removeIcon(target: IconTarget): Promise<void> {
  if (target.kind === "egg") {
    await unwrap(
      api.DELETE("/api/application/eggs/{egg_id}/icon", {
        params: { path: { egg_id: target.id } },
      }),
    );
  } else {
    await unwrap(
      api.DELETE("/api/client/servers/{server_id}/icon", {
        params: { path: { server_id: target.id } },
      }),
    );
  }
}
