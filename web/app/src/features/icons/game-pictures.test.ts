import { describe, expect, it } from "vitest";
import { GAME_PICTURES, gamePictureFor } from "@/features/icons/game-pictures";

const idFor = (name: string, tags: string[] = []) => gamePictureFor({ name, tags })?.id;

// Task: TASK-0571
describe("game pictures", () => {
  it("lists every game once, with a plain https address", () => {
    expect(new Set(GAME_PICTURES.map((picture) => picture.id)).size).toBe(GAME_PICTURES.length);
    for (const { url } of GAME_PICTURES) {
      const parsed = new URL(url);
      expect(parsed.protocol).toBe("https:");
      expect(parsed.port).toBe("");
      expect(parsed.username).toBe("");
    }
  });

  it("knows an egg by its name, also with the usual additions", () => {
    expect(idFor("Rust")).toBe("rust");
    expect(idFor("Rust Autowipe")).toBe("rust");
    expect(idFor("Valheim BepInEx")).toBe("valheim");
    for (const name of ["CS2", "Counter-Strike 2", "Counter Strike 2", "CounterStrike2"]) {
      expect(idFor(name)).toBe("counter-strike-2");
    }
    expect(idFor("Garrys Mod")).toBe("garrys-mod");
  });

  it("falls back to the tags and prefers the name", () => {
    expect(idFor("Survival", ["palworld"])).toBe("palworld");
    expect(idFor("Terraria", ["rust"])).toBe("terraria");
  });

  it('takes a loader or "vanilla" for Minecraft only without another game', () => {
    for (const name of ["Vanilla", "Vanilla Minecraft", "Paper", "Forge", "Fabric", "Bedrock"]) {
      expect(idFor(name)).toBe("minecraft");
    }
    expect(idFor("Terraria Vanilla")).toBe("terraria");
    expect(idFor("Vanilla Rust")).toBe("rust");
    expect(idFor("Mordhau Vanilla")).toBeUndefined();
  });

  it("keeps similar names apart and leaves unknown games alone", () => {
    expect(idFor("Sons Of The Forest")).toBe("sons-of-the-forest");
    expect(idFor("The Forest")).toBe("the-forest");
    expect(idFor("Velocity")).toBe("velocity");
    expect(idFor("Trusted Proxy")).toBeUndefined();
    expect(idFor("Node.js", ["generic"])).toBeUndefined();
  });
});
