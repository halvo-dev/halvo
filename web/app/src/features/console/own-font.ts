// TASK-0590 (F2-UI-04): the account's uploaded console font in the terminal.
// The file comes from the panel's own API and only while the account uses it.
// Its bytes go straight to the CSS Font Loading API: no blob or data address,
// so `font-src 'self'` stays as it is, and the browser checks the file before
// it becomes a font of the page.
import { queryOptions, useQuery } from "@tanstack/react-query";
import { consoleFontQueryKey } from "@/features/account/applied-preferences";
import { api, unwrap } from "@/lib/api";

const ownFontQueryOptions = queryOptions({
  queryKey: consoleFontQueryKey,
  queryFn: ({ signal }) =>
    unwrap(api.GET("/api/client/account/console-font", { parseAs: "arrayBuffer", signal })),
  // It changes only when the account says so (`useAccountChangeSync`, the preferences page).
  staleTime: Number.POSITIVE_INFINITY,
  retry: false,
});

/** `off` also stands for a file that cannot be read: the font of the list is shown. */
export type OwnFont = { state: "off" | "pending" } | { state: "ready"; file: ArrayBuffer };

/** The bytes of the account's font while `used`; a replaced font keeps the old one until it is there. */
export function useOwnFont(used: boolean): OwnFont {
  const { data, isError } = useQuery({ ...ownFontQueryOptions, enabled: used });
  if (!used) return { state: "off" };
  if (data !== undefined) return { state: "ready", file: data };
  return { state: isError ? "off" : "pending" };
}

export interface OwnFace {
  /** A name of this app, never one from the file or the account. */
  family: string;
  /** Takes the font off the page. */
  release: () => void;
}

let faces = 0;

/** Makes `file` a font of the page. Rejects when the browser cannot read it. */
export async function loadOwnFace(file: ArrayBuffer): Promise<OwnFace> {
  if (typeof FontFace !== "function" || !document.fonts) {
    throw new Error("the browser has no Font Loading API");
  }
  faces += 1;
  // Its own name for every file: xterm measures again only for another name.
  const family = `Halvo Own Console Font ${faces}`;
  const face = new FontFace(family, file, { display: "block" });
  await face.load();
  document.fonts.add(face);
  return { family, release: () => void document.fonts.delete(face) };
}
