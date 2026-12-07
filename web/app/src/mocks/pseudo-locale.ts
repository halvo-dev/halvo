// MOCK BUILDS ONLY (SPEC-0013 D18, TASK-0125): the pseudo-locale en-XA for the
// Playwright layout run (`--project=mock-en-XA`). A browser whose language is
// en-XA gets the English catalog transformed by pseudo-text.ts wherever
// English would apply. Imported from main.tsx behind the mock-mode branch, so
// it is never part of a production bundle.
import type { Messages } from "@lingui/core";
import { i18n, setCatalogAlias } from "@/lib/i18n";
import { messages as enMessages } from "@/locales/en/messages.po";
import { accent, PSEUDO_CLOSE, PSEUDO_LOCALE, PSEUDO_OPEN, padding } from "@/mocks/pseudo-text";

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

/** Accents the literal text of a compiled message, choices (plural, select) included. */
function accentTokens(tokens: readonly Token[]): Token[] {
  return tokens.map((token) => {
    if (typeof token === "string") return accent(token);
    const [name, type, choices] = token;
    if (typeof choices !== "object" || choices === null) return token;
    const mapped: Record<string, unknown> = {};
    for (const [key, value] of Object.entries(choices)) {
      mapped[key] =
        key !== "offset" && Array.isArray(value) ? accentTokens(value as Token[]) : value;
    }
    return [name, type, mapped];
  });
}

/** The en-XA catalog: every English message accented, bracketed and padded by 40 %. */
export function pseudoMessages(source: Messages): Messages {
  const out: Messages = {};
  for (const [id, message] of Object.entries(source)) {
    const tokens: Token[] = Array.isArray(message) ? (message as Token[]) : [String(message)];
    const length = textLength(tokens);
    out[id] = [
      PSEUDO_OPEN,
      ...accentTokens(tokens),
      padding(length),
      PSEUDO_CLOSE,
    ] as Messages[string];
  }
  return out;
}

/**
 * Switches English to en-XA when the browser asks for it (the e2e project's
 * locale); main.tsx activates the first language after this.
 */
export function installPseudoLocale(): void {
  if (window.navigator.language !== PSEUDO_LOCALE) return;
  i18n.load(PSEUDO_LOCALE, pseudoMessages(enMessages));
  setCatalogAlias((locale) => (locale === "en" ? PSEUDO_LOCALE : locale));
}
