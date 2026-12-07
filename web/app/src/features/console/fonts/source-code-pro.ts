// Source Code Pro (@fontsource/source-code-pro, OFL-1.1; docs/licenses.md): the latin and
// latin-ext subsets in the two weights the console uses (400, and 700 for
// ESC[1m bold). The unicode ranges are those of the package's own 400.css and
// 700.css, so the browser fetches a latin-ext file only for a glyph it needs.
// The package's LICENSE (copyright and OFL text) ships in this chunk with the
// files, as OFL-1.1 §2 requires for every redistributed copy.

import latin400 from "@fontsource/source-code-pro/files/source-code-pro-latin-400-normal.woff2?url";
import latin700 from "@fontsource/source-code-pro/files/source-code-pro-latin-700-normal.woff2?url";
import latinext400 from "@fontsource/source-code-pro/files/source-code-pro-latin-ext-400-normal.woff2?url";
import latinext700 from "@fontsource/source-code-pro/files/source-code-pro-latin-ext-700-normal.woff2?url";
import packageLicense from "@fontsource/source-code-pro/LICENSE?raw";
import type { ConsoleFontFaces } from "@/features/console/console-fonts";

const LATIN =
  "U+0000-00FF,U+0131,U+0152-0153,U+02BB-02BC,U+02C6,U+02DA,U+02DC,U+0304,U+0308,U+0329,U+2000-206F,U+20AC,U+2122,U+2191,U+2193,U+2212,U+2215,U+FEFF,U+FFFD";
const LATIN_EXT =
  "U+0100-02BA,U+02BD-02C5,U+02C7-02CC,U+02CE-02D7,U+02DD-02FF,U+0304,U+0308,U+0329,U+1D00-1DBF,U+1E00-1E9F,U+1EF2-1EFF,U+2020,U+20A0-20AB,U+20AD-20C4,U+2113,U+2C60-2C7F,U+A720-A7FF";

export const fonts: ConsoleFontFaces = {
  family: "Source Code Pro",
  // The package's LICENSE names "Google Inc."; the fonts themselves (name ID 0) carry
  // Adobe's notice with the Reserved Font Name "Source" (docs/licenses.md).
  license: `\u00a9 2023 Adobe (http://www.adobe.com/), with Reserved Font Name \u2018Source\u2019.\n\n${packageLicense}`,
  faces: [
    { url: latin400, weight: "400", unicodeRange: LATIN, primary: true },
    { url: latin700, weight: "700", unicodeRange: LATIN, primary: true },
    { url: latinext400, weight: "400", unicodeRange: LATIN_EXT, primary: false },
    { url: latinext700, weight: "700", unicodeRange: LATIN_EXT, primary: false },
  ],
};
