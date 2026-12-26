// Alpenglow: the picture tile in front of a server's name. The four motifs
// (src/assets/alpenglow/tile-*.webp) are a stable, purely decorative fallback:
// the server id picks one, so a server keeps its tile in every list and on
// every device. The motif says nothing about the game, the world or the state.
import cabin from "@/assets/alpenglow/tile-cabin.webp";
import meadow from "@/assets/alpenglow/tile-meadow.webp";
import portal from "@/assets/alpenglow/tile-portal.webp";
import snow from "@/assets/alpenglow/tile-snow.webp";
import { useState } from "react";
import { cn } from "@/lib/utils";

const TILES = [meadow, cabin, portal, snow] as const;

const SIZES = {
  sm: { pixels: 32, className: "size-8" },
  md: { pixels: 38, className: "size-[38px]" },
  lg: { pixels: 48, className: "size-12" },
} as const;

export type ServerThumbSize = keyof typeof SIZES;

/** FNV-1a over the id: the same id gives the same tile everywhere. */
export function serverTileIndex(serverId: string): number {
  let hash = 0x811c9dc5;
  for (let index = 0; index < serverId.length; index++) {
    hash = Math.imul(hash ^ serverId.charCodeAt(index), 0x01000193);
  }
  // The low bits of FNV are its weakest; fold the high half into them.
  return ((hash ^ (hash >>> 16)) >>> 0) % TILES.length;
}

export function ServerThumb({
  serverId,
  size: sizeProp,
  src,
  className,
}: {
  serverId: string;
  /** `sm` 32 px, `md` 38 px (lists, the default), `lg` 48 px (the server page). */
  size?: ServerThumbSize;
  /** A real image of this server; without one the id picks a tile. */
  src?: string | undefined;
  className?: string;
}) {
  const size = SIZES[sizeProp ?? "md"];
  // A picture that does not load (a suspended server, a lost connection) falls back to the tile.
  const [failed, setFailed] = useState<string | undefined>(undefined);
  const picture = src === failed ? undefined : src;
  return (
    <img
      data-slot="server-thumb"
      src={picture ?? TILES[serverTileIndex(serverId)]}
      onError={picture === undefined ? undefined : () => setFailed(picture)}
      alt=""
      width={size.pixels}
      height={size.pixels}
      decoding="async"
      draggable={false}
      className={cn(
        "shrink-0 rounded-lg bg-secondary object-cover outline-1 -outline-offset-1 outline-foreground/10 select-none",
        size.className,
        className,
      )}
    />
  );
}
