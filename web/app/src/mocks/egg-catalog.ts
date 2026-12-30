// TASK-0279: the egg seeds of the eggs page scenarios. `eggs-many` holds
// twelve eggs over every category of components/category-model.ts (with one
// unknown tag and one egg without tags), long German names and both sources;
// `eggs-index-down` keeps the `servers` eggs while every index source is
// unreachable.
import type { EggIndexSource, EggRecord } from "@/lib/api";
import { makeEggRecord, makePaperDefinition, makeVariable } from "@/mocks/fixtures";

/** 256 values, the bound of a list rule: two known ones, then maps with a long last name. */
export function longValueList(): string[] {
  const maps = Array.from({ length: 253 }, (_, i) => `map_${String(i + 1).padStart(3, "0")}`);
  return ["stable", "experimental", ...maps, `zz_${"unbreakable".repeat(20)}`];
}

function egg(
  index: number,
  name: string,
  tags: string[],
  options: {
    servers?: number;
    images?: number;
    variables?: number;
    imported?: boolean;
    updated?: string;
  } = {},
): EggRecord {
  const base = makePaperDefinition();
  const images = Array.from({ length: options.images ?? 1 }, (_, i) => ({
    label: `Image ${i + 1}`,
    ref: `ghcr.io/example/yolks:image_${i + 1}`,
  }));
  const variables = Array.from({ length: options.variables ?? 2 }, (_, i) =>
    makeVariable({ env_name: `VAR_${i + 1}`, name: `Variable ${i + 1}` }),
  );
  const id = `egg_01jd00000000000000000001${String(index).padStart(2, "0")}`;
  return makeEggRecord({
    id,
    version: 1 + (index % 4),
    definition: { ...base, name, tags, images, variables },
    source:
      options.imported === false
        ? null
        : {
            format: "PTDL_v2",
            source_uuid: null,
            update_url: null,
            sha256: "c".repeat(64),
            imported_at: "2026-11-20T10:00:00Z",
          },
    server_count: options.servers ?? 0,
    updated_at: options.updated ?? `2026-11-${String(10 + index).padStart(2, "0")}T09:30:00Z`,
  });
}

export function manyEggs(): EggRecord[] {
  return [
    egg(1, "Paper", ["minecraft", "paper"], { servers: 4, images: 3, variables: 5 }),
    egg(2, "Purpur", ["minecraft", "purpur"], { servers: 1, images: 2, variables: 4 }),
    egg(3, "Fabric", ["minecraft", "fabric"], { variables: 3 }),
    egg(
      4,
      "Forge-Modpack-Server mit automatischer Mod-Synchronisierung und Weltsicherung",
      ["minecraft", "forge", "modpack"],
      { servers: 2, images: 2, variables: 7 },
    ),
    egg(5, "Velocity", ["minecraft", "proxy"], { servers: 1, variables: 2 }),
    egg(6, "BungeeCord", ["bungeecord"], { imported: false, variables: 1 }),
    egg(7, "Counter-Strike 2", ["steam", "source"], { servers: 1, variables: 6 }),
    egg(8, "Garry's Mod", ["steamcmd", "srcds"], { variables: 8 }),
    egg(9, "TeamSpeak 3", ["teamspeak"], { servers: 1, variables: 2 }),
    egg(10, "Discord-Bot (Node.js)", ["discord", "nodejs"], { imported: false, variables: 4 }),
    egg(11, "MariaDB", ["mariadb"], { variables: 3, updated: "2026-11-29T18:05:00Z" }),
    egg(12, "Valheim", ["valheim"], { servers: 1, variables: 5 }),
  ];
}

/** Every source of the `eggs-index-down` scenario: unreachable, nothing listed. */
export function unreachableSources(sources: EggIndexSource[]): EggIndexSource[] {
  return sources.map((source) => ({
    ...source,
    state: {
      ...source.state,
      state: "unreachable",
      egg_count: 0,
      error_code: "egg_fetch_failed",
    },
  }));
}
