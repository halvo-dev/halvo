import type { ReactNode } from "react";
import { cn } from "@/lib/utils";
import { Illustration } from "./illustration";
import type { IllustrationName } from "./illustration-model";

// TASK-0272 AC-02: the spot art of the empty states. A small contour island
// (three rings, like a node on the dashboard relief, with no load) and a map
// symbol in its middle that names the place: a peak for servers, a beacon for
// nodes, a camp for backups and so on. Always decorative; the empty state's
// own heading and text carry the meaning.

export type VignetteKind =
  | "servers"
  | "nodes"
  | "backups"
  | "schedules"
  | "databases"
  | "subusers"
  | "users"
  | "search"
  /** The finished setup: a summit with a flag. */
  | "summit";

const W = 96;
const H = 72;
/** The island's rings, coast first. */
const RINGS = ["coast", "slope", "top"] as const;

/** A seed per kind, so every island has its own coastline. */
const SEEDS: Record<VignetteKind, number> = {
  servers: 0.4,
  nodes: 1.9,
  backups: 3.1,
  schedules: 4.4,
  databases: 5.2,
  subusers: 2.6,
  users: 0.9,
  search: 3.8,
  summit: 5.9,
};

/** The raster illustration that replaces the vignette once Jonas adds it. */
const RASTER: Partial<Record<VignetteKind, IllustrationName>> = {
  servers: "empty-servers",
  nodes: "empty-nodes",
  backups: "empty-backups",
};

/** Ring `index` (0 = coast) of an island, as SVG points. */
export function islandPoints(index: number, seed: number): string {
  const cx = W / 2;
  const cy = H / 2 + 2;
  const base = 40 * (1 - index * 0.27);
  const points: string[] = [];
  for (let step = 0; step < 48; step += 1) {
    const angle = (step / 48) * 2 * Math.PI;
    const r =
      base *
      (1 +
        0.11 * Math.sin(3 * angle + seed + index * 0.5) +
        0.06 * Math.sin(5 * angle + seed * 1.7 - index * 0.3));
    points.push(
      `${(cx + r * Math.cos(angle)).toFixed(1)},${(cy + r * Math.sin(angle) * 0.62).toFixed(1)}`,
    );
  }
  return points.join(" ");
}

/** The map symbol in the island's middle (centre 48, 38). */
function MapSymbol({ kind }: { kind: VignetteKind }): ReactNode {
  const ink = "fill-muted-foreground";
  const glow = "fill-primary";
  const line = "fill-none stroke-muted-foreground [stroke-width:1.4] [stroke-linecap:round]";
  switch (kind) {
    case "servers":
      // A peak, its summit lit.
      return (
        <>
          <path d="M38 44 48 28l10 16z" className={ink} />
          <path d="m48 28-3.4 5.4h6.8z" className={glow} />
        </>
      );
    case "nodes":
      // An unlit beacon on the hill.
      return (
        <>
          <path d="M45 44 46.5 32h3L51 44z" className={ink} />
          <path d="m44 32 4-4 4 4z" className={ink} />
          <circle cx="48" cy="25" r="1.6" className={glow} />
        </>
      );
    case "backups":
      // A camp: a tent with its door.
      return (
        <>
          <path d="M37 44 48 29l11 15z" className={ink} />
          <path d="m48 36-3.5 8h7z" className={glow} />
        </>
      );
    case "schedules":
      // A waypoint flag.
      return (
        <>
          <path d="M44 45V27" className={line} />
          <path d="M45 27.5h11l-3 4 3 4H45z" className={glow} />
        </>
      );
    case "databases":
      // A cairn of three stones.
      return (
        <>
          <ellipse cx="48" cy="42" rx="8" ry="3" className={ink} />
          <ellipse cx="48" cy="36.5" rx="6" ry="2.6" className={ink} />
          <ellipse cx="48" cy="31.5" rx="4" ry="2.2" className={glow} />
        </>
      );
    case "subusers":
      // A shared trail: two markers joined by a dashed path.
      return (
        <>
          <path d="M40 41c3-6 13-2 16-9" className={cn(line, "[stroke-dasharray:2_2.5]")} />
          <circle cx="40" cy="41" r="2.6" className={ink} />
          <circle cx="56" cy="32" r="2.6" className={glow} />
        </>
      );
    case "users":
      // Two huts.
      return (
        <>
          <path d="M36 44v-7l5-5 5 5v7z" className={ink} />
          <path d="M50 44v-9l6-6 6 6v9z" className={ink} />
          <path d="M54.5 44v-5h3v5z" className={glow} />
        </>
      );
    case "search":
      // A survey mark: a ring and a cross, nothing found at it.
      return (
        <>
          <circle cx="48" cy="36" r="7" className={line} />
          <path d="M48 25v6M48 41v6M37 36h6M53 36h6" className={line} />
          <circle cx="48" cy="36" r="1.8" className={glow} />
        </>
      );
    case "summit":
      // The summit reached: a peak with a flag on top.
      return (
        <>
          <path d="M36 45 48 30l12 15z" className={ink} />
          <path d="M48 31V21" className={line} />
          <path d="M48.8 21.2h7l-2 2.6 2 2.6h-7z" className={glow} />
        </>
      );
  }
}

/** The code-native island. */
export function ReliefVignette({ kind, className }: { kind: VignetteKind; className?: string }) {
  const seed = SEEDS[kind];
  return (
    <svg
      viewBox={`0 0 ${W} ${H}`}
      aria-hidden="true"
      focusable="false"
      data-vignette={kind}
      className={cn("block h-auto w-[5.5rem] shrink-0 sm:w-28", className)}
    >
      {RINGS.map((ring, index) => (
        <polygon
          key={ring}
          points={islandPoints(index, seed)}
          className={cn(
            "fill-none [stroke-linejoin:round]",
            index === 0
              ? "stroke-border-strong [stroke-width:1.1] [stroke-dasharray:3_3]"
              : "stroke-border-strong [stroke-width:1.1]",
          )}
        />
      ))}
      <MapSymbol kind={kind} />
    </svg>
  );
}

/**
 * The art of an empty state: the raster illustration where layer B has one
 * (servers, nodes, backups) and the file exists, else the island.
 */
export function EmptyStateArt({ kind }: { kind: VignetteKind }) {
  const vignette = <ReliefVignette kind={kind} />;
  const raster = RASTER[kind];
  if (raster === undefined) return vignette;
  return <Illustration name={raster} fallback={vignette} className="w-32 sm:w-40" />;
}
