// The checks of the message catalogs (TASK-0602) for scripts/i18n-check.mjs;
// never part of a bundle. en and de are extracted in full. The other catalogs
// are reviewed by the community and hold translated messages only, so a change
// of the UI does not touch them: what they lack is shown in English.
import { createCompiledCatalog } from "@lingui/cli/api";
import type { CatalogType, MessageType } from "@lingui/conf";
import { formatter } from "@lingui/format-po";

const format = formatter({ lineNumbers: false });

type Token = string | [name: string, type?: string, format?: unknown];

/** A choice that is made to read a message: the form of a plural, the case of a select. */
interface Choice {
  name: string;
  type: string;
  key: string;
  /** Every key of this plural or select. */
  keys: string[];
}

/** One way to read a message, with the text of one branch of each plural and select. */
interface Reading {
  choices: Choice[];
  /** `name`, or `name, type`. The "#" of a plural is the name of the plural. */
  args: Set<string>;
  /** Lingui numbers the tags; "<file>" is text. */
  tags: Set<string>;
}

interface Shape {
  /** The plurals and selects, a select with its cases. */
  structure: Set<string>;
  /** Tags that are not closed, or not in the order they were opened. */
  unbalanced: boolean;
  plurals: { name: string; ordinal: boolean; choices: string[] }[];
  readings: Reading[];
}

export function parseCatalog(locale: string, po: string): Promise<CatalogType> {
  return Promise.resolve(
    format.parse(po, { locale, sourceLocale: "en", filename: `${locale}/messages.po` }),
  );
}

function isFuzzy({ extra }: MessageType): boolean {
  const flags: unknown = (extra as { flags?: unknown } | undefined)?.flags;
  return Array.isArray(flags) && flags.includes("fuzzy");
}

/** How the check names a message: its English text, and its context if it has one. */
function label(message: MessageType, id: string): string {
  const text = JSON.stringify(message.message ?? id);
  return message.context === undefined ? text : `${text} (${message.context})`;
}

function compile(locale: string, texts: Record<string, string>) {
  const { source, errors } = createCompiledCatalog(locale, texts, { namespace: "json" });
  const { messages } = JSON.parse(source) as { messages: Record<string, Token[] | string> };
  return { messages, errors: new Map(errors.map(({ id, error }) => [id, error.message])) };
}

const isPlural = (type: string) => type === "plural" || type === "selectordinal";

/** Two plurals of one number take the same form, if both have it. */
function contradict(a: Choice, b: Choice): boolean {
  return (
    a.name === b.name &&
    a.type === b.type &&
    a.key !== b.key &&
    (a.keys.includes(b.key) || b.keys.includes(a.key))
  );
}

function joined(a: Reading, b: Reading): Reading[] {
  if (a.choices.some((one) => b.choices.some((other) => contradict(one, other)))) return [];
  return [
    {
      choices: [...a.choices, ...b.choices],
      args: new Set([...a.args, ...b.args]),
      tags: new Set([...a.tags, ...b.tags]),
    },
  ];
}

function shapeOf(message: Token[] | string): Shape {
  const shape: Shape = { structure: new Set(), unbalanced: false, plurals: [], readings: [] };
  /** The readings of `tokens`; `counted` is the plural a "#" in them belongs to. */
  const visit = (tokens: Token[], counted: string | undefined): Reading[] => {
    let readings: Reading[] = [{ choices: [], args: new Set(), tags: new Set() }];
    const add = (part: Reading[]) => {
      readings = readings.flatMap((reading) => part.flatMap((next) => joined(reading, next)));
    };
    const open: string[] = [];
    for (const token of tokens) {
      if (token === "#" && counted !== undefined) {
        add([{ choices: [], args: new Set([counted]), tags: new Set() }]);
        continue;
      }
      if (typeof token === "string") {
        const tags = new Set<string>();
        for (const [tag, closing, name = "", selfClosing] of token.matchAll(/<(\/?)(\d+)(\/?)>/g)) {
          tags.add(selfClosing ? tag : `<${name}>`);
          if (selfClosing) continue;
          if (!closing) open.push(name);
          else if (open.pop() !== name) shape.unbalanced = true;
        }
        add([{ choices: [], args: new Set(), tags }]);
        continue;
      }
      const [name, type, choices] = token;
      if (type === undefined || typeof choices !== "object" || choices === null) {
        const arg = type === undefined ? name : `${name}, ${type}`;
        add([{ choices: [], args: new Set([arg]), tags: new Set() }]);
        continue;
      }
      const branches = Object.entries(choices).filter(([key]) => key !== "offset");
      const keys = branches.map(([key]) => key);
      if (isPlural(type)) {
        shape.structure.add(`${name}, ${type}`);
        shape.plurals.push({ name, ordinal: type === "selectordinal", choices: keys });
      } else shape.structure.add(`${name}, ${type}: ${[...keys].sort().join(" ")}`);
      add(
        branches.flatMap(([key, branch]) =>
          visit(
            Array.isArray(branch) ? (branch as Token[]) : [String(branch)],
            isPlural(type) ? name : counted,
          ).flatMap((reading) =>
            joined(
              { choices: [{ name, type, key, keys }], args: new Set(), tags: new Set() },
              reading,
            ),
          ),
        ),
      );
    }
    if (open.length > 0) shape.unbalanced = true;
    return readings;
  };
  shape.readings = visit(typeof message === "string" ? [message] : message, undefined);
  return shape;
}

/**
 * The plural forms whole numbers take in `locale`. Forms only fractions or
 * millions take (Czech "many", French "many") may be left out; they read "other".
 */
function pluralForms(locale: string, ordinal: boolean): Map<string, number[]> {
  const rules = new Intl.PluralRules(locale, { type: ordinal ? "ordinal" : "cardinal" });
  const forms = new Map<string, number[]>();
  for (let n = 0; n <= 200; n++) {
    const form = rules.select(n);
    forms.set(form, [...(forms.get(form) ?? []), n]);
  }
  return forms;
}

const list = (values: Set<string>) =>
  values.size === 0 ? "none" : [...values].sort().join(", ").replaceAll("  ", " ");

const same = (a: Set<string>, b: Set<string>) =>
  a.size === b.size && [...a].every((value) => b.has(value));

/** The numbers a plural form stands for in `locale`, out of the first 200. */
function numbersOf(locale: string, { type, key }: Choice): number[] {
  if (/^\d+$/.test(key)) return [Number(key)];
  return pluralForms(locale, type === "selectordinal").get(key) ?? [];
}

/**
 * Whether a translated reading may be measured by an English one: the same case
 * of each select, and "other" of each plural. A form for a single number may also
 * follow the English form for that number, which can say "this file".
 */
function comparable(locale: string, got: Reading, want: Reading): boolean {
  return want.choices.every((english) => {
    const own = got.choices.filter((c) => c.name === english.name && c.type === english.type);
    if (!isPlural(english.type)) return own.every((c) => c.key === english.key);
    if (english.key === "other") return true;
    const [number, ...more] = own.flatMap((c) => numbersOf(locale, c));
    return (
      number !== undefined && more.length === 0 && numbersOf("en", english).join() === `${number}`
    );
  });
}

/** What a reading of the translation says too much or too little, compared with English. */
function readingProblem(locale: string, got: Reading, english: Reading[]): string | undefined {
  // A form for a single number ("one file") needs no number.
  const implied = got.choices.filter((c) => isPlural(c.type) && numbersOf(locale, c).length === 1);
  const problems = english
    .filter((want) => comparable(locale, got, want))
    .map((want) => {
      const args = new Set(got.args);
      for (const { name } of implied) if (want.args.has(name)) args.add(name);
      if (!same(args, want.args)) {
        return `placeholders ${list(got.args)}, in English ${list(want.args)}`;
      }
      if (!same(got.tags, want.tags)) {
        return `tags ${list(got.tags)}, in English ${list(want.tags)}`;
      }
      return undefined;
    });
  if (problems.includes(undefined)) return undefined;
  const where = got.choices.map(({ name, key }) => `${name} ${key}`).join(", ");
  return where === "" ? problems[0] : `${problems[0]} (for ${where})`;
}

/** The messages a PO file holds more than once; the parser keeps only the last. */
export function repeatedMessages(po: string): string[] {
  const seen = new Set<string>();
  const problems: string[] = [];
  const text = String.raw`((?:"(?:[^"\\]|\\.)*"\s*)+)`;
  for (const [, context = "", id = ""] of po.matchAll(
    new RegExp(`^(?:msgctxt ${text})?msgid ${text}`, "gm"),
  )) {
    const [ctx, msgid] = [context, id].map((part) =>
      [...part.matchAll(/"((?:[^"\\]|\\.)*)"/g)].map(([, line]) => line).join(""),
    );
    const key = `${ctx}\u0004${msgid}`;
    if (seen.has(key)) problems.push(`"${msgid}"${ctx ? ` (${ctx})` : ""}: listed more than once`);
    seen.add(key);
  }
  return problems;
}

/** What is wrong with the messages of a catalog. Missing ones are for the caller to judge. */
export function catalogProblems(
  locale: string,
  catalog: CatalogType,
  english: CatalogType,
): string[] {
  const problems: string[] = [];
  const texts: Record<string, string> = {};
  const sources: Record<string, string> = {};
  for (const [id, message] of Object.entries(catalog)) {
    const source = english[id];
    if (source === undefined || message.obsolete) {
      problems.push(`${label(message, id)}: this message no longer exists`);
    } else if (!message.translation?.trim()) {
      problems.push(`${label(message, id)}: no translation`);
    } else if (isFuzzy(message)) {
      problems.push(`${label(message, id)}: marked as fuzzy, so nobody has confirmed it`);
    } else {
      texts[id] = message.translation;
      sources[id] = source.translation || (source.message ?? id);
    }
  }
  // A catalog that exists is offered as a language, which would then read English.
  if (Object.keys(texts).length === 0 && problems.length === 0) {
    return ["the catalog holds no translation"];
  }
  const translated = compile(locale, texts);
  const original = compile("en", sources);
  for (const id of Object.keys(texts)) {
    const name = label(catalog[id] ?? {}, id);
    const error = translated.errors.get(id);
    if (error !== undefined) {
      problems.push(`${name}: not a valid message: ${error}`);
      continue;
    }
    const got = shapeOf(translated.messages[id] ?? "");
    const want = shapeOf(original.messages[id] ?? "");
    const wrong = same(got.structure, want.structure)
      ? got.readings.map((r) => readingProblem(locale, r, want.readings)).find((p) => p)
      : `placeholders ${list(got.structure)}, in English ${list(want.structure)}`;
    if (wrong !== undefined) problems.push(`${name}: ${wrong}`);
    else if (got.unbalanced) {
      problems.push(`${name}: a tag is not closed, or closed in the wrong order`);
    }
    for (const plural of got.plurals) {
      const forms = pluralForms(locale, plural.ordinal);
      // English has no form of its own for one ("# changed"): a language with no more
      // forms than English can do the same.
      const single = !want.plurals.some((p) => p.name === plural.name && p.choices.includes("one"));
      if (single && forms.size <= 2) continue;
      const absent = [...forms]
        .filter(
          ([form, numbers]) =>
            !plural.choices.includes(form) &&
            !numbers.every((n) => plural.choices.includes(String(n))),
        )
        .map(([form]) => form);
      if (absent.length > 0) {
        problems.push(`${name}: the plural of ${plural.name} lacks ${absent.join(", ")}`);
      }
    }
  }
  return problems;
}

/** The messages `catalog` has no translation for, as entries of a PO file. */
export async function missingMessages(
  locale: string,
  catalog: CatalogType,
  english: CatalogType,
): Promise<{ count: number; po: string }> {
  const missing = Object.entries(english).filter(([id]) => !catalog[id]?.translation);
  const po = await format.serialize(
    Object.fromEntries(missing.map(([id, message]) => [id, { ...message, translation: "" }])),
    { locale, sourceLocale: "en", filename: `${locale}/messages.po`, existing: undefined },
  );
  return { count: missing.length, po };
}

/** The catalog without the messages that no longer exist or have no translation. */
export async function pruned(
  locale: string,
  po: string,
  english: CatalogType,
): Promise<{ removed: number; po: string }> {
  const catalog = await parseCatalog(locale, po);
  const kept = Object.entries(catalog).filter(
    ([id, message]) => english[id] !== undefined && !message.obsolete && message.translation,
  );
  const removed = Object.keys(catalog).length - kept.length;
  if (removed === 0) return { removed, po };
  return {
    removed,
    po: await format.serialize(Object.fromEntries(kept), {
      locale,
      sourceLocale: "en",
      filename: `${locale}/messages.po`,
      existing: po,
    }),
  };
}
