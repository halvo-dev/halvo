// Text from a schedule file or another user, shown so that nothing in it is
// overlooked (T-B07): what would be invisible, reorder the text or look like a
// normal space appears as its code point.
import { visibleName } from "@/features/files/paths";

/**
 * What `visibleName` leaves as it is although nobody can see it: other
 * characters without a glyph, every space but the normal one, the blank
 * braille pattern and half a surrogate pair. The variation selector stays
 * after an emoji, where it is part of the picture.
 */
const UNSEEN =
  /(?<!\p{Extended_Pictographic})\ufe0f|(?![ \ufe0f])[\p{Default_Ignorable_Code_Point}\p{Zs}\p{Cs}\u2800]/gu;

function codePoint(char: string): string {
  return `⟨U+${(char.codePointAt(0) ?? 0).toString(16).toUpperCase().padStart(4, "0")}⟩`;
}

/** Spaces at the start and the end are shown as well: they are easy to miss and count. */
export function visibleText(text: string): string {
  return visibleName(text)
    .replace(UNSEEN, codePoint)
    .replace(/^ +| +$/g, (spaces) => codePoint(" ").repeat(spaces.length));
}
