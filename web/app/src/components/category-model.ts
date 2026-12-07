// TASK-0279: the category of an egg (and of the servers made from it), read
// from the egg's own tags. Halvo ships no game logos (trademarks); a category
// is drawn as a terrain glyph (category-glyph.tsx) and named in text. The
// first tag that names a known category wins; an egg whose tags name none
// falls into "other" under its first tag, an egg without tags under no tag.

export type CategoryKind = "minecraft" | "proxy" | "steam" | "voice" | "bot" | "database" | "other";

/** Tags (lower case) that name a category. Proxies win over Minecraft. */
const TAGS: Readonly<Record<string, CategoryKind>> = {
  velocity: "proxy",
  bungeecord: "proxy",
  waterfall: "proxy",
  proxy: "proxy",
  minecraft: "minecraft",
  paper: "minecraft",
  purpur: "minecraft",
  folia: "minecraft",
  spigot: "minecraft",
  bukkit: "minecraft",
  fabric: "minecraft",
  forge: "minecraft",
  neoforge: "minecraft",
  quilt: "minecraft",
  bedrock: "minecraft",
  modpack: "minecraft",
  steam: "steam",
  steamcmd: "steam",
  source: "steam",
  srcds: "steam",
  teamspeak: "voice",
  mumble: "voice",
  voice: "voice",
  discord: "bot",
  bot: "bot",
  nodejs: "bot",
  python: "bot",
  mariadb: "database",
  mysql: "database",
  postgres: "database",
  postgresql: "database",
  redis: "database",
  mongodb: "database",
  database: "database",
};

/** The precedence when an egg's tags name several categories. */
const ORDER: readonly CategoryKind[] = ["proxy", "minecraft", "steam", "voice", "bot", "database"];

export interface Category {
  kind: CategoryKind;
  /**
   * The group key: the kind for known categories, `other:<first tag>` for
   * unknown tags and `other:` for an egg without tags.
   */
  key: string;
  /** The first tag of an "other" egg (shown as its name); "" without tags. */
  tag: string;
}

export function categoryOf(tags: readonly string[]): Category {
  const kinds = new Set<CategoryKind>();
  for (const tag of tags) {
    const kind = Object.hasOwn(TAGS, tag.toLowerCase()) ? TAGS[tag.toLowerCase()] : undefined;
    if (kind !== undefined) kinds.add(kind);
  }
  const known = ORDER.find((kind) => kinds.has(kind));
  if (known !== undefined) return { kind: known, key: known, tag: "" };
  const first = tags[0]?.toLowerCase() ?? "";
  return { kind: "other", key: `other:${first}`, tag: first };
}

/**
 * Items grouped by category: known categories in ORDER, then the other tags
 * alphabetically, then the items without tags. Items keep their order inside
 * a group.
 */
export function groupByCategory<T>(
  items: readonly T[],
  tagsOf: (item: T) => readonly string[],
): { category: Category; items: T[] }[] {
  const groups = new Map<string, { category: Category; items: T[] }>();
  for (const item of items) {
    const category = categoryOf(tagsOf(item));
    const group = groups.get(category.key);
    if (group === undefined) groups.set(category.key, { category, items: [item] });
    else group.items.push(item);
  }
  const rank = (category: Category) => {
    const index = ORDER.indexOf(category.kind);
    if (index >= 0) return index;
    return category.tag === "" ? ORDER.length + 1 : ORDER.length;
  };
  return [...groups.values()].sort(
    (a, b) =>
      rank(a.category) - rank(b.category) || a.category.tag.localeCompare(b.category.tag, "en"),
  );
}
