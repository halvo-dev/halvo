// TASK-0571: where the picture of a known game is. Halvo ships only these
// addresses, never the pictures: they belong to the publishers. The panel
// downloads one when somebody with the permission picks it
// (POST …/icon/fetch), stores its own copy and never asks again.
//
// Steam: the library cover of the game (not of its dedicated server, which
// has none). Lists show the top square of a cover, where most titles are; a
// game with its title further down has the store's wide picture instead, whose
// middle holds the title. Minecraft: the box art of the Microsoft Store.

export interface GamePicture {
  id: string;
  /** A proper name, the same in every language. */
  name: string;
  url: string;
  /** Tested against the name and the tags of an egg, lower case. */
  match: RegExp;
}

function steam(
  id: string,
  name: string,
  appId: number,
  match: RegExp,
  file: "library_600x900" | "capsule_616x353" = "library_600x900",
): GamePicture {
  return {
    id,
    name,
    match,
    url: `https://shared.steamstatic.com/store_item_assets/steam/apps/${appId}/${file}.jpg`,
  };
}

/**
 * The first match wins: "Ascended" before "Evolved". Minecraft comes last, its
 * words (Forge, Fabric, Paper) also stand in the names of other games' eggs.
 */
export const GAME_PICTURES: readonly GamePicture[] = [
  {
    id: "velocity",
    name: "Velocity",
    url: "https://avatars.githubusercontent.com/u/41710604",
    match: /\bvelocity\b/,
  },
  steam("7-days-to-die", "7 Days to Die", 251570, /\b7 ?days to die\b|\b7dtd\b/),
  steam("abiotic-factor", "Abiotic Factor", 427410, /\babiotic factor\b/),
  steam(
    "ark-ascended",
    "ARK: Survival Ascended",
    2399830,
    /\bark\b.*\bascended\b/,
    "capsule_616x353",
  ),
  steam("ark-evolved", "ARK: Survival Evolved", 346110, /\bark\b/),
  steam("arma-3", "Arma 3", 107410, /\barma ?3\b/),
  steam("astroneer", "Astroneer", 361420, /\bastroneer\b/),
  steam("barotrauma", "Barotrauma", 602960, /\bbarotrauma\b/),
  steam("conan-exiles", "Conan Exiles", 440900, /\bconan exiles\b/),
  steam("core-keeper", "Core Keeper", 1621690, /\bcore ?keeper\b/),
  steam("counter-strike-2", "Counter-Strike 2", 730, /\bcounter[- ]?strike ?2\b|\bcs2\b/),
  steam("dayz", "DayZ", 221100, /\bdayz\b/),
  steam("dont-starve-together", "Don't Starve Together", 322330, /\bdon.?t starve\b/),
  steam("eco", "Eco", 382310, /\beco\b/),
  steam("enshrouded", "Enshrouded", 1203620, /\benshrouded\b/),
  steam("factorio", "Factorio", 427520, /\bfactorio\b/, "capsule_616x353"),
  steam("garrys-mod", "Garry's Mod", 4000, /\bgarry.?s ?mod\b|\bgmod\b/),
  steam("icarus", "Icarus", 1149460, /\bicarus\b/),
  steam("insurgency-sandstorm", "Insurgency: Sandstorm", 581320, /\bsandstorm\b/),
  steam("killing-floor-2", "Killing Floor 2", 232090, /\bkilling floor ?2\b/),
  steam("left-4-dead-2", "Left 4 Dead 2", 550, /\bleft 4 dead ?2\b|\bl4d2\b/),
  steam("palworld", "Palworld", 1623730, /\bpalworld\b/),
  steam("project-zomboid", "Project Zomboid", 108600, /\bzomboid\b/),
  steam("rust", "Rust", 252490, /\brust\b/, "capsule_616x353"),
  steam("satisfactory", "Satisfactory", 526870, /\bsatisfactory\b/),
  steam("sons-of-the-forest", "Sons Of The Forest", 1326470, /\bsons of the forest\b/),
  steam("soulmask", "Soulmask", 2646460, /\bsoulmask\b/, "capsule_616x353"),
  steam("space-engineers", "Space Engineers", 244850, /\bspace engineers\b/),
  steam("squad", "Squad", 393380, /\bsquad\b/),
  steam("starbound", "Starbound", 211820, /\bstarbound\b/),
  steam("team-fortress-2", "Team Fortress 2", 440, /\bteam fortress ?2\b|\btf2\b/),
  steam("terraria", "Terraria", 105600, /\bterraria\b|\btshock\b/),
  steam("the-forest", "The Forest", 242760, /\bthe forest\b/),
  steam("unturned", "Unturned", 304930, /\bunturned\b/),
  steam("v-rising", "V Rising", 1604030, /\bv ?rising\b/, "capsule_616x353"),
  steam("valheim", "Valheim", 892970, /\bvalheim\b/),
  {
    id: "minecraft",
    name: "Minecraft",
    url: "https://store-images.s-microsoft.com/image/apps.54465.14492077886571533.be42f4bd-887b-4430-8ed0-622341b4d2b0.5054cf02-8b0f-47e2-9d15-7ddc81f63638?w=512&h=512",
    // "Vanilla" alone is Mojang's server; with another word it says nothing on the game.
    match:
      /\b(minecraft|paper|purpur|folia|spigot|bukkit|fabric|forge|neoforge|quilt|sponge|curseforge|modrinth|bedrock)\b|^vanilla$/,
  },
];

/** The picture that fits an egg by its name, else by its tags; undefined for an unknown game. */
export function gamePictureFor(egg: {
  name: string;
  tags: readonly string[];
}): GamePicture | undefined {
  const find = (text: string) => {
    const lower = text.toLowerCase().replaceAll("_", " ");
    return GAME_PICTURES.find((picture) => picture.match.test(lower));
  };
  return find(egg.name) ?? find(egg.tags.join(" , "));
}
