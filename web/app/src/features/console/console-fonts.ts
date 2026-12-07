// The bundled console fonts (ADR-0002: no external font host; SPEC-0009 D25).
// Each family is its own chunk, imported only when a console asks for it, so
// no other page loads a font module or file. The faces are registered through
// the CSS Font Loading API instead of a stylesheet: the @fontsource subset
// stylesheets carry no unicode-range, so latin and latin-ext would replace
// each other, and the files come from this origin (`font-src 'self'`).
import type { ConsoleFontFamily } from "@/features/account/applied-preferences";

export interface ConsoleFontFace {
  /** A bundled asset URL of this origin, never a value from the account. */
  url: string;
  weight: "400" | "700";
  unicodeRange: string;
  /** The latin faces are loaded before the console switches to the family. */
  primary: boolean;
}

export interface ConsoleFontFaces {
  family: string;
  /** The copyright and license text of the font package, shipped with it (OFL-1.1 §2). */
  license: string;
  faces: readonly ConsoleFontFace[];
}

type BundledFamily = Exclude<ConsoleFontFamily, "system">;

const MODULES: Record<BundledFamily, () => Promise<{ fonts: ConsoleFontFaces }>> = {
  jetbrains_mono: () => import("@/features/console/fonts/jetbrains-mono"),
  fira_code: () => import("@/features/console/fonts/fira-code"),
  source_code_pro: () => import("@/features/console/fonts/source-code-pro"),
  ibm_plex_mono: () => import("@/features/console/fonts/ibm-plex-mono"),
};

/** One registration per family and page load. */
const registered = new Map<BundledFamily, Promise<void>>();

async function register(family: BundledFamily): Promise<void> {
  const { fonts } = await MODULES[family]();
  const faces = fonts.faces.map((face) => {
    const fontFace = new FontFace(fonts.family, `url("${face.url}") format("woff2")`, {
      weight: face.weight,
      style: "normal",
      display: "swap",
      unicodeRange: face.unicodeRange,
    });
    document.fonts.add(fontFace);
    return { fontFace, primary: face.primary };
  });
  try {
    await Promise.all(faces.filter((face) => face.primary).map(({ fontFace }) => fontFace.load()));
  } catch (error) {
    // Unregister, so a later attempt does not add the faces twice.
    for (const { fontFace } of faces) document.fonts.delete(fontFace);
    throw error;
  }
}

/**
 * Loads a bundled console font. Resolves once its latin faces are ready (at
 * once for `system`), so the terminal measures its cells with the real font.
 * Never rejects: without the Font Loading API, or when a file fails, the
 * console keeps the system monospace stack that follows every family.
 */
export async function loadConsoleFont(family: ConsoleFontFamily): Promise<void> {
  if (family === "system") return;
  if (typeof FontFace !== "function" || typeof document === "undefined" || !document.fonts) {
    return;
  }
  let pending = registered.get(family);
  if (pending === undefined) {
    pending = register(family);
    registered.set(family, pending);
    // A failed load may succeed on the next console visit.
    pending.catch(() => registered.delete(family));
  }
  try {
    await pending;
  } catch {
    // The fallback stack is in place; nothing else to do.
  }
}
