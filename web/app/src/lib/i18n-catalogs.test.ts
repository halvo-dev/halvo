// Task: TASK-0602 AC-01
import { mkdirSync, mkdtempSync, realpathSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { type Messages, setupI18n } from "@lingui/core";
import { lingui } from "@lingui/vite-plugin";
import { build, type Rolldown } from "vite";
import { afterEach, describe, expect, it } from "vitest";
import {
  catalogProblems,
  missingMessages,
  parseCatalog,
  pruned,
} from "../../scripts/i18n-catalogs.ts";

const FILES = "{count, plural, one {# file} other {# files}}";
const ENGLISH = `msgid ""
msgstr ""
"Language: en\\n"

msgid "Save"
msgstr "Save"

msgid "Delete {name}"
msgstr "Delete {name}"

msgid "Read the <0>guide</0> or <1>ask</1>."
msgstr "Read the <0>guide</0> or <1>ask</1>."

msgid "${FILES}"
msgstr "${FILES}"

msgid "{0, plural, other {# changed}}"
msgstr "{0, plural, other {# changed}}"

msgid "{kind, select, a {Apple} other {Fruit}}"
msgstr "{kind, select, a {Apple} other {Fruit}}"

msgctxt "verb"
msgid "Open"
msgstr "Open"
`;

const entry = (id: string, text: string) => `msgid "${id}"\nmsgstr "${text}"\n`;

async function problems(locale: string, po: string) {
  return catalogProblems(locale, await parseCatalog(locale, po), await parseCatalog("en", ENGLISH));
}

describe("catalogProblems", () => {
  it("accepts messages that are missing", async () => {
    expect(await problems("fr", "")).toEqual([]);
    expect(await problems("fr", entry("Save", "Enregistrer"))).toEqual([]);
  });

  it("accepts placeholders and tags in another order", async () => {
    const po = [
      entry("Delete {name}", "Supprimer {name}"),
      entry("Read the <0>guide</0> or <1>ask</1>.", "<1>Demandez</1> ou lisez le <0>guide</0>."),
      entry("{kind, select, a {Apple} other {Fruit}}", "{kind, select, a {Pomme} other {Fruit}}"),
    ].join("\n");
    expect(await problems("fr", po)).toEqual([]);
  });

  it.each([
    ["a message that no longer exists", entry("Gone", "Parti"), '"Gone": this message no longer'],
    ["the same text in another context", entry("Open", "Ouvrir"), '"Open": this message no longer'],
    [
      "an obsolete message",
      '#~ msgid "Save"\n#~ msgstr "Enregistrer"\n',
      '"Save": this message no',
    ],
    ["an empty translation", entry("Save", ""), '"Save": no translation'],
    [
      "another placeholder",
      entry("Delete {name}", "Supprimer {nom}"),
      '"Delete {name}": placeholders nom, in English name',
    ],
    [
      "a lost placeholder",
      entry("Delete {name}", "Supprimer"),
      '"Delete {name}": placeholders none, in English name',
    ],
    [
      "a lost tag",
      entry("Read the <0>guide</0> or <1>ask</1>.", "Lisez le <0>guide</0>."),
      "tags <0>, in English <0>, <1>",
    ],
    [
      "a tag that is not closed",
      entry("Read the <0>guide</0> or <1>ask</1>.", "Lisez le <0>guide ou <1>demandez</1>."),
      "a tag is not closed",
    ],
    [
      "a translated choice",
      entry("{kind, select, a {Apple} other {Fruit}}", "{kind, select, b {Pomme} other {Fruit}}"),
      "placeholders kind, select: b other, in English kind, select: a other",
    ],
    ["broken syntax", entry("Delete {name}", "Supprimer {name"), "not a valid message"],
  ])("refuses %s", async (_, po, problem) => {
    const found = await problems("fr", po);
    expect(found).toHaveLength(1);
    expect(found[0]).toContain(problem);
  });

  // Task: TASK-0602 AC-01
  it("asks for the plural forms of the language", async () => {
    const two = entry(FILES, "{count, plural, one {# plik} other {# plików}}");
    expect(await problems("pl", two)).toEqual([`"${FILES}": the plural of count lacks many, few`]);
    expect(await problems("ar", two)).toEqual([
      `"${FILES}": the plural of count lacks zero, two, few, many`,
    ]);
    expect(await problems("ja", entry(FILES, "{count, plural, other {#個}}"))).toEqual([]);
    // Czech "many" is for fractions, French "many" for millions: both read "other".
    expect(
      await problems("cs", entry(FILES, "{count, plural, one {#} few {#} other {#}}")),
    ).toEqual([]);
    expect(await problems("fr", entry(FILES, "{count, plural, one {#} other {#}}"))).toEqual([]);
    // English has one form only, so the word may not change here either.
    expect(
      await problems(
        "pl",
        entry("{0, plural, other {# changed}}", "{0, plural, other {Zmiany: #}}"),
      ),
    ).toEqual([]);
  });
});

describe("missingMessages", () => {
  it("lists what a catalog lacks as entries to fill in", async () => {
    const english = await parseCatalog("en", ENGLISH);
    const none = await missingMessages("pt-BR", {}, english);
    expect(none.count).toBe(7);
    const some = await missingMessages(
      "pt-BR",
      await parseCatalog("pt-BR", entry("Save", "Salvar")),
      english,
    );
    expect(some.count).toBe(6);
    expect(some.po).toContain('msgid "Delete {name}"\nmsgstr ""');
    expect(some.po).toContain('msgctxt "verb"\nmsgid "Open"\nmsgstr ""');
    expect(some.po).not.toContain('msgid "Save"');
  });
});

describe("pruned", () => {
  it("removes only messages that no longer exist or are empty", async () => {
    const english = await parseCatalog("en", ENGLISH);
    const po = [entry("Save", "Zapisz"), entry("Gone", "Nie ma"), entry("Delete {name}", "")];
    const result = await pruned("pl", po.join("\n"), english);
    expect(result.removed).toBe(2);
    expect(Object.values(await parseCatalog("pl", result.po)).map((m) => m.message)).toEqual([
      "Save",
    ]);
    const clean = entry("Save", "Zapisz");
    expect(await pruned("pl", clean, english)).toEqual({ removed: 0, po: clean });
  });
});

describe("a partly translated catalog in the build", () => {
  let dir = "";
  afterEach(() => rmSync(dir, { recursive: true, force: true }));

  /** Builds the catalogs like the app does and returns the messages of `directory`. */
  async function built(directory: string, po: string): Promise<Messages> {
    dir = realpathSync(mkdtempSync(join(tmpdir(), "halvo-catalogs-")));
    for (const [name, text] of [
      ["en", ENGLISH],
      [directory, po],
    ] as const) {
      mkdirSync(join(dir, name));
      writeFileSync(join(dir, name, "messages.po"), text);
    }
    writeFileSync(
      join(dir, "lingui.config.mjs"),
      `export default { sourceLocale: "en", locales: ["en", "${directory}"], catalogs: [{ path: "<rootDir>/{locale}/messages", include: [] }] };`,
    );
    const result = (await build({
      root: dir,
      configFile: false,
      logLevel: "silent",
      plugins: [lingui({ cwd: dir })],
      build: {
        write: false,
        lib: { entry: join(dir, directory, "messages.po"), formats: ["es"], fileName: "messages" },
      },
    })) as Rolldown.RolldownOutput[];
    const code = result[0]?.output[0].code ?? "";
    const module = (await import(
      /* @vite-ignore */ `data:text/javascript,${encodeURIComponent(code)}`
    )) as { messages: Messages };
    return module.messages;
  }

  /** The text of the English message `text` in `locale`. */
  async function reader(locale: string, directory: string, po: string) {
    const i18n = setupI18n({ locale, messages: { [locale]: await built(directory, po) } });
    const english = await parseCatalog("en", ENGLISH);
    return (text: string, values?: Record<string, unknown>) => {
      const id = Object.keys(english).find((key) => english[key]?.message === text) ?? "";
      return i18n._(id, values);
    };
  }

  // Task: TASK-0602 AC-01
  it("shows English for the rest, message by message", async () => {
    const text = await reader("pt-BR", "pt_BR", entry("Save", "Salvar"));
    expect(text("Save")).toBe("Salvar");
    expect(text("Delete {name}", { name: "world" })).toBe("Delete world");
    expect(text("Open")).toBe("Open");
  });

  // Task: TASK-0602 AC-01
  it("picks the Polish plural form", async () => {
    const po = entry(
      FILES,
      "{count, plural, one {# plik} few {# pliki} many {# plików} other {# pliku}}",
    );
    const text = await reader("pl", "pl", po);
    const shown = [0, 1, 2, 5, 12, 22, 25, 1.5].map((count) => text(FILES, { count }));
    expect(shown).toEqual([
      "0 plików",
      "1 plik",
      "2 pliki",
      "5 plików",
      "12 plików",
      "22 pliki",
      "25 plików",
      "1,5 pliku",
    ]);
  });

  // Task: TASK-0602 AC-01
  it("picks the Arabic plural form", async () => {
    const po = entry(
      FILES,
      "{count, plural, zero {لا ملفات} one {ملف واحد} two {ملفان} few {# ملفات} many {# ملفًا} other {# ملف}}",
    );
    const text = await reader("ar", "ar", po);
    const shown = [0, 1, 2, 3, 11, 100].map((count) => text(FILES, { count }));
    const number = new Intl.NumberFormat("ar");
    expect(shown).toEqual([
      "لا ملفات",
      "ملف واحد",
      "ملفان",
      `${number.format(3)} ملفات`,
      `${number.format(11)} ملفًا`,
      `${number.format(100)} ملف`,
    ]);
  });
});
