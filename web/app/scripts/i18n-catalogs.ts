// The checks of the message catalogs (TASK-0602) for scripts/i18n-check.mjs;
// never part of a bundle. en and de are extracted in full. The other catalogs
// are reviewed by the community and hold translated messages only, so a change
// of the UI does not touch them: what they lack is shown in English.
import { createCompiledCatalog } from "@lingui/cli/api";
import type { CatalogType, MessageType } from "@lingui/conf";
import { formatter } from "@lingui/format-po";

const format = formatter({ lineNumbers: false });

type Token = string | [name: string, type?: string, format?: unknown];

/** The arguments and the tags (Lingui numbers them, "<file>" is text) of a message. */
interface Shape {
  /** `name`, or `name, type`; of a select also its choices. */
  args: Set<string>;
  tags: Set<string>;
  /** Tags that are not closed, or not in the order they were opened. */
  unbalanced: boolean;
  /** The choices of each plural and selectordinal. */
  plurals: { name: string; ordinal: boolean; choices: string[] }[];
}

export function parseCatalog(locale: string, po: string): Promise<CatalogType> {
  return Promise.resolve(
    format.parse(po, { locale, sourceLocale: "en", filename: `${locale}/messages.po` }),
  );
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

function shapeOf(message: Token[] | string): Shape {
  const shape: Shape = { args: new Set(), tags: new Set(), unbalanced: false, plurals: [] };
  const visit = (tokens: Token[]) => {
    const open: string[] = [];
    for (const token of tokens) {
      if (typeof token === "string") {
        for (const [tag, closing, name = "", selfClosing] of token.matchAll(/<(\/?)(\d+)(\/?)>/g)) {
          shape.tags.add(selfClosing ? tag : `<${name}>`);
          if (selfClosing) continue;
          if (!closing) open.push(name);
          else if (open.pop() !== name) shape.unbalanced = true;
        }
        continue;
      }
      const [name, type, choices] = token;
      if (type === undefined || typeof choices !== "object" || choices === null) {
        shape.args.add(type === undefined ? name : `${name}, ${type}`);
        continue;
      }
      const branches = Object.entries(choices).filter(([key]) => key !== "offset");
      const keys = branches.map(([key]) => key);
      if (type === "select") shape.args.add(`${name}, select: ${keys.sort().join(" ")}`);
      else if (type === "plural" || type === "selectordinal") {
        shape.args.add(`${name}, ${type}`);
        shape.plurals.push({ name, ordinal: type === "selectordinal", choices: keys });
      } else shape.args.add(`${name}, ${type}`);
      for (const [, branch] of branches) {
        if (Array.isArray(branch)) visit(branch as Token[]);
        else if (typeof branch === "string") visit([branch]);
      }
    }
    if (open.length > 0) shape.unbalanced = true;
  };
  visit(typeof message === "string" ? [message] : message);
  // "#" is the number of its plural; a form like "one file" needs none.
  shape.args.delete("#");
  // {count} next to its plural is the same number and may be left out or added.
  for (const { name } of shape.plurals) shape.args.delete(name);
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
    } else if (!message.translation) {
      problems.push(`${label(message, id)}: no translation`);
    } else {
      texts[id] = message.translation;
      sources[id] = source.translation || (source.message ?? id);
    }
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
    if (!same(got.args, want.args)) {
      problems.push(`${name}: placeholders ${list(got.args)}, in English ${list(want.args)}`);
    }
    if (!same(got.tags, want.tags)) {
      problems.push(`${name}: tags ${list(got.tags)}, in English ${list(want.tags)}`);
    } else if (got.unbalanced) {
      problems.push(`${name}: a tag is not closed, or closed in the wrong order`);
    }
    for (const plural of got.plurals) {
      // English has no form of its own for one ("# changed"): "other" may do here as well.
      if (!want.plurals.some((p) => p.name === plural.name && p.choices.includes("one"))) continue;
      const absent = [...pluralForms(locale, plural.ordinal)]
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
