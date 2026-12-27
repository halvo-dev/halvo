// Task: TASK-0588 AC-01
import { StreamLanguage } from "@codemirror/language";
import { describe, expect, it } from "vitest";
import { languageExtension, languageFor } from "@/features/files/code-editor";
import {
  chooseLanguage,
  chosenLanguage,
  detectLanguage,
  isLanguageId,
  LANGUAGE_IDS,
  type LanguageId,
} from "@/features/files/languages";

describe("language detection by file name (TASK-0588 AC-01)", () => {
  // Task: TASK-0588 AC-01
  it.each<[string, LanguageId]>([
    ["ops.json", "json"],
    ["pack.mcmeta", "json"],
    ["config.yml", "yaml"],
    ["PAPER-GLOBAL.YAML", "yaml"],
    ["velocity.toml", "toml"],
    ["server.properties", "properties"],
    [".env", "properties"],
    ["GameUserSettings.ini", "ini"],
    ["server.cfg", "ini"],
    ["my.conf", "ini"],
    ["log4j2.xml", "xml"],
    ["index.html", "html"],
    ["start.sh", "shell"],
    [".bashrc", "shell"],
    ["init.lua", "lua"],
    ["index.js", "javascript"],
    ["mod.mjs", "javascript"],
    ["eula.txt", "plain"],
    ["latest.log", "plain"],
    ["README", "plain"],
  ])("%s is %s", (name, language) => {
    expect(detectLanguage(name)).toBe(language);
  });

  // Task: TASK-0588 AC-01
  it("looks through the ending of a kept or disabled copy", () => {
    expect(detectLanguage("config.yml.bak")).toBe("yaml");
    expect(detectLanguage("server.cfg.old.disabled")).toBe("ini");
    expect(detectLanguage(".bak")).toBe("plain");
    expect(detectLanguage("notes.old")).toBe("plain");
  });

  it("does not take a name for a property of the table", () => {
    expect(detectLanguage("constructor")).toBe("plain");
    expect(detectLanguage("a.constructor")).toBe("plain");
    expect(detectLanguage(".json")).toBe("plain");
  });

  // Task: TASK-0588 AC-01
  it("has a mode for every language but plain text", () => {
    for (const id of LANGUAGE_IDS) {
      if (id === "plain") expect(languageExtension(id)).toEqual([]);
      else expect(languageExtension(id)).not.toEqual([]);
    }
    expect(languageFor("init.lua")).toBeInstanceOf(StreamLanguage);
    expect(languageFor("eula.txt")).toEqual([]);
  });

  // Task: TASK-0588 AC-01
  it("keeps the choice per server and file, and forgets it", () => {
    chooseLanguage("srv_a", "start", "shell");
    expect(chosenLanguage("srv_a", "start")).toBe("shell");
    expect(chosenLanguage("srv_a", "other")).toBeUndefined();
    expect(chosenLanguage("srv_b", "start")).toBeUndefined();
    chooseLanguage("srv_a", "start", undefined);
    expect(chosenLanguage("srv_a", "start")).toBeUndefined();
    expect(isLanguageId("auto")).toBe(false);
  });
});
