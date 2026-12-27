// TEST ONLY (SPEC-0013 D18, TASK-0125): the text transform of the pseudo-locale
// en-XA. It accents every ASCII letter, wraps each message in brackets and
// pads it by 40 % of its text, so the Playwright layout run sees text as long
// as German and notices truncation (a cut-off "]"). Used by the mock build
// (pseudo-locale.ts) and by the e2e specs to find texts; never shipped. No
// imports, so Playwright can load it directly.
// TASK-0602: ar-XB, English in Arabic letters, shows the UI right-to-left
// before an Arabic translation exists.

const ACCENTS: Record<string, string> = {
  a: "á",
  b: "ƀ",
  c: "ç",
  d: "ð",
  e: "é",
  f: "ƒ",
  g: "ĝ",
  h: "ĥ",
  i: "í",
  j: "ĵ",
  k: "ķ",
  l: "ĺ",
  m: "ṁ",
  n: "ñ",
  o: "ó",
  p: "þ",
  q: "ǫ",
  r: "ŕ",
  s: "š",
  t: "ţ",
  u: "ú",
  v: "ṽ",
  w: "ŵ",
  x: "ẋ",
  y: "ý",
  z: "ž",
  A: "Á",
  B: "Ɓ",
  C: "Ç",
  D: "Ð",
  E: "É",
  F: "Ƒ",
  G: "Ĝ",
  H: "Ĥ",
  I: "Í",
  J: "Ĵ",
  K: "Ķ",
  L: "Ĺ",
  M: "Ṁ",
  N: "Ñ",
  O: "Ó",
  P: "Þ",
  Q: "Ǫ",
  R: "Ŕ",
  S: "Š",
  T: "Ţ",
  U: "Ú",
  V: "Ṽ",
  W: "Ŵ",
  X: "Ẋ",
  Y: "Ý",
  Z: "Ž",
};

/** The pseudo-locale's tag (a private-use region of BCP 47). */
export const PSEUDO_LOCALE = "en-XA";
/** The right-to-left pseudo-locale: Arabic rules, English in Arabic letters. */
export const PSEUDO_RTL_LOCALE = "ar-XB";
/** Added per message: 40 % of its text length, at least one. */
export const PSEUDO_PAD = "~";
export const PSEUDO_OPEN = "[";
export const PSEUDO_CLOSE = "]";

/** Accents the letters of `text` (nothing else changes). */
export function accent(text: string): string {
  let out = "";
  for (const char of text) out += ACCENTS[char] ?? char;
  return out;
}

const ARABIC = "ابتثجحخدذرزسشصضطظعغفقكلمنه";

/** Writes the letters of `text` in Arabic, which makes it right-to-left. */
export function arabicLetters(text: string): string {
  return text.replace(
    /[a-z]/gi,
    (letter) => ARABIC[letter.toLowerCase().charCodeAt(0) - "a".charCodeAt(0)] ?? letter,
  );
}

/** The padding of a message whose text parts have `length` characters. */
export function padding(length: number): string {
  return PSEUDO_PAD.repeat(Math.max(1, Math.ceil(length * 0.4)));
}

function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/**
 * A pattern that matches `english` as the pseudo-locale renders it, also
 * when it is part of a longer accessible name: accented letters, with the
 * brackets and padding of any message allowed between characters.
 */
export function pseudoPattern(english: string, { exact = true } = {}): RegExp {
  const filler = `[${escapeRegExp(PSEUDO_OPEN + PSEUDO_CLOSE + PSEUDO_PAD)}]*`;
  const body = [...english].map((char) => escapeRegExp(accent(char))).join(filler);
  return new RegExp(exact ? `^${filler}${body}${filler}$` : body);
}
