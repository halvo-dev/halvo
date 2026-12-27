// MOCK BUILDS ONLY (SPEC-0013 D18, TASK-0125): the pseudo-locale en-XA for the
// Playwright layout run (`--project=mock-en-XA`). A browser whose language is
// en-XA gets the English catalog transformed by pseudo-text.ts wherever
// English would apply. Imported from main.tsx behind the mock-mode branch, so
// it is never part of a production bundle (scripts/entry-budget.ts checks it).
// TASK-0602: ar-XB does the same with Arabic letters, right-to-left.
import type { Messages } from "@lingui/core";
import { i18n, setCatalogAlias } from "@/lib/i18n";
import { messages as enMessages } from "@/locales/en/messages.po";
import {
  accent,
  arabicLetters,
  PSEUDO_CLOSE,
  PSEUDO_LOCALE,
  PSEUDO_OPEN,
  PSEUDO_RTL_LOCALE,
  padding,
} from "@/mocks/pseudo-text";

type Token = string | unknown[];

/** The literal text length of a compiled message (placeholders not counted). */
function textLength(tokens: readonly Token[]): number {
  let length = 0;
  for (const token of tokens) {
    if (typeof token === "string") length += [...token].length;
    else {
      const choices = token[2];
      if (typeof choices === "object" && choices !== null) {
        let longest = 0;
        for (const [key, value] of Object.entries(choices)) {
          if (key !== "offset" && Array.isArray(value)) {
            longest = Math.max(longest, textLength(value as Token[]));
          }
        }
        length += longest;
      }
    }
  }
  return length;
}

/** Applies `write` to the literal text of a compiled message, choices (plural, select) included. */
function mapText(tokens: readonly Token[], write: (text: string) => string): Token[] {
  return tokens.map((token) => {
    if (typeof token === "string") return write(token);
    const [name, type, choices] = token;
    if (typeof choices !== "object" || choices === null) return token;
    const mapped: Record<string, unknown> = {};
    for (const [key, value] of Object.entries(choices)) {
      mapped[key] =
        key !== "offset" && Array.isArray(value) ? mapText(value as Token[], write) : value;
    }
    return [name, type, mapped];
  });
}

function tokensOf(message: Messages[string]): Token[] {
  return Array.isArray(message) ? (message as Token[]) : [String(message)];
}

/** The en-XA catalog: every English message accented, bracketed and padded by 40 %. */
export function pseudoMessages(source: Messages): Messages {
  const out: Messages = {};
  for (const [id, message] of Object.entries(source)) {
    const tokens = tokensOf(message);
    const length = textLength(tokens);
    out[id] = [
      PSEUDO_OPEN,
      ...mapText(tokens, accent),
      padding(length),
      PSEUDO_CLOSE,
    ] as Messages[string];
  }
  return out;
}

/** The ar-XB catalog: every English message in Arabic letters. */
export function arabicMessages(source: Messages): Messages {
  return Object.fromEntries(
    Object.entries(source).map(([id, message]) => [
      id,
      mapText(tokensOf(message), arabicLetters) as Messages[string],
    ]),
  );
}

/**
 * Switches English to a pseudo-locale when the browser asks for it (the e2e
 * project's or test's locale); main.tsx activates the first language after this.
 */
export function installPseudoLocale(): void {
  const wanted = window.navigator.language;
  if (wanted !== PSEUDO_LOCALE && wanted !== PSEUDO_RTL_LOCALE) return;
  const write = wanted === PSEUDO_LOCALE ? pseudoMessages : arabicMessages;
  i18n.load(wanted, write(enMessages));
  setCatalogAlias((locale) => (locale === "en" ? wanted : locale));
}
