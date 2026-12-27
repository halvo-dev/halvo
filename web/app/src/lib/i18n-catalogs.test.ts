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
  repeatedMessages,
} from "../../scripts/i18n-catalogs.ts";

const FILES = "{count, plural, one {# file} other {# files}}";
const HOSTS = "{count, plural, one {# host on {node}} other {# hosts on <0>{node}</0>}}";
const GUARD = "{n, plural, =0 {Lost on {node}.} other {Lost on # nodes.}}";
const RANK = "{n, selectordinal, one {#st} two {#nd} few {#rd} other {#th}}";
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

msgid "${HOSTS}"
msgstr "${HOSTS}"

msgid "${GUARD}"
msgstr "${GUARD}"

msgid "${RANK}"
msgstr "${RANK}"

msgctxt "verb"
msgid "Open"
msgstr "Open"
`;

const entry = (id: string, text: string) => `msgid "${id}"\nmsgstr "${text}"\n`;

async function problems(locale: string, po: string) {
  const catalog = await parseCatalog(locale, po);
  return [
    ...repeatedMessages(po),
    ...catalogProblems(locale, catalog, await parseCatalog("en", ENGLISH)),
  ];
}

describe("catalogProblems", () => {
  it("accepts messages that are missing", async () => {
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
    ["a translation of spaces", entry("Save", "  "), '"Save": no translation'],
    ["a fuzzy translation", `#, fuzzy\n${entry("Save", "Sauver")}`, '"Save": marked as fuzzy'],
    ["a catalog without a translation", "", "the catalog holds no translation"],
    [
      "a message listed twice",
      [entry("Save", "Enregistrer"), entry("Save", "Sauver")].join("\n"),
      '"Save": listed more than once',
    ],
    [
      "a message listed twice, split over lines",
      `${entry("Delete {name}", "Supprimer {name}")}\nmsgid ""\n"Delete "\n"{name}"\nmsgstr "Effacer {name}"\n`,
      '"Delete {name}": listed more than once',
    ],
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

  it("tells the same text in two contexts apart", async () => {
    const po = `msgctxt "verb"\n${entry("Open", "Ouvrir")}\nmsgctxt "state"\n${entry("Open", "Ouvert")}`;
    expect(repeatedMessages(po)).toEqual([]);
  });

  // Every form of a plural is measured by the English "other".
  it.each([
    [
      "fr",
      "the number of every form",
      FILES,
      "{count, plural, one {fichier} other {fichiers}}",
      "none, in English count",
    ],
    [
      "ru",
      "the number of a form for 1, 21 and 31",
      FILES,
      "{count, plural, one {один файл} few {# файла} many {# файлов} other {# файла}}",
      "none, in English count (for count one)",
    ],
    [
      "fr",
      "a placeholder of one form",
      HOSTS,
      "{count, plural, one {# hôte} other {# hôtes sur <0>{node}</0>}}",
      "count, in English count, node (for count one)",
    ],
    [
      "fr",
      "a tag of one form",
      HOSTS,
      "{count, plural, one {# hôte sur {node}} other {# hôtes sur <0>{node}</0>}}",
      "tags none, in English <0> (for count one)",
    ],
    [
      "fr",
      "a placeholder too many in one form",
      FILES,
      "{count, plural, one {# fichier} other {# fichiers sur {node}}}",
      "count, node, in English count (for count other)",
    ],
  ])("%s: refuses a plural without %s", async (locale, _, id, text, problem) => {
    const found = await problems(locale, entry(id, text));
    expect(found).toHaveLength(1);
    expect(found[0]).toContain(problem);
  });

  it.each([
    ["es", FILES, "{count, plural, one {un archivo} other {# archivos}}"],
    ["ar", FILES, "{count, plural, zero {لا} one {ملف} two {ملفان} few {#} many {#} other {#}}"],
    // The number may be written as the argument, and the sentence may move into the forms.
    ["fr", FILES, "{count, plural, one {{count} fichier} other {{count} fichiers}}"],
    ["de", HOSTS, "{count, plural, one {Ein Host auf {node}} other {# Hosts auf <0>{node}</0>}}"],
    ["de", GUARD, "{n, plural, =0 {Ausfall auf {node}.} other {Ausfall auf # Knoten.}}"],
    // "=1" is the only number of the Polish "one".
    ["pl", FILES, "{count, plural, =1 {plik} few {# pliki} many {# plików} other {# pliku}}"],
  ])("%s: accepts %s as %s", async (locale, id, text) => {
    expect(await problems(locale, entry(id, text))).toEqual([]);
  });

  it("asks an ordinal for the forms of ordinals", async () => {
    // Italian has a form for the 8th, the 11th and the 80th, and for no such number of files.
    expect(
      await problems("it", entry(RANK, "{n, selectordinal, many {l’#º} other {il #º}}")),
    ).toEqual([]);
    expect(await problems("it", entry(RANK, "{n, selectordinal, other {il #º}}"))).toEqual([
      `"${RANK}": the plural of n lacks many`,
    ]);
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
    // English has one form only: enough for a language with no more forms than English.
    const changed = "{0, plural, other {# changed}}";
    expect(await problems("fr", entry(changed, "{0, plural, other {Modifiés : #}}"))).toEqual([]);
    expect(await problems("pl", entry(changed, "{0, plural, other {Zmiany: #}}"))).toEqual([
      `"${changed}": the plural of 0 lacks many, one, few`,
    ]);
  });
});

describe("missingMessages", () => {
  it("lists what a catalog lacks as entries to fill in", async () => {
    const english = await parseCatalog("en", ENGLISH);
    const none = await missingMessages("pt-BR", {}, english);
    expect(none.count).toBe(10);
    const some = await missingMessages(
      "pt-BR",
      await parseCatalog("pt-BR", entry("Save", "Salvar")),
      english,
    );
    expect(some.count).toBe(9);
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
