// TASK-0272 AC-04: the slots for the raster illustrations of layer B
// (docs/design/illustrations.md). Jonas drops the files into
// `src/components/illustrations/art/` and the next build picks them up: Vite
// fingerprints them like every other asset, no new dependency, no code change.
// Until a file is there, the slot shows its code-native fallback.
//
// File names: `<name>.<avif|webp|png>` is the 1x file, `<name>@2x.<ext>` the 2x
// one. AVIF and WebP are offered as <source>s, PNG (or WebP) is the <img>.

/** The illustrations of docs/design/illustrations.md, with their 1x size in CSS px. */
export const ILLUSTRATIONS = {
  "hero-signin": { width: 1200, height: 800 },
  "wizard-done": { width: 600, height: 450 },
  "empty-servers": { width: 400, height: 300 },
  "empty-backups": { width: 400, height: 300 },
  "empty-nodes": { width: 400, height: 300 },
  "not-found": { width: 600, height: 450 },
  error: { width: 600, height: 450 },
  maintenance: { width: 600, height: 450 },
} as const;

export type IllustrationName = keyof typeof ILLUSTRATIONS;

const FORMATS = ["avif", "webp", "png"] as const;
type Format = (typeof FORMATS)[number];

export interface IllustrationSources {
  /** <source> elements, best format first; `srcSet` carries 1x and 2x. */
  sources: { type: string; srcSet: string }[];
  /** The <img> fallback (PNG, else WebP, else AVIF). */
  src: string;
  /** srcset of the <img> when its format has a 2x file. */
  srcSet: string | undefined;
  width: number;
  height: number;
}

/** Splits `…/art/<name>[@2x].<ext>` into its parts; undefined for other files. */
function parse(path: string): { name: string; density: 1 | 2; format: Format } | undefined {
  const match = /(?:^|\/)([a-z-]+)(@2x)?\.(avif|webp|png)$/.exec(path);
  if (match === null) return undefined;
  const [, name = "", dense, format] = match;
  return { name, density: dense === undefined ? 1 : 2, format: format as Format };
}

/**
 * The sources of one illustration from the bundled files (`path → URL`), or
 * undefined while no 1x file of it exists in any format.
 */
export function illustrationSources(
  name: IllustrationName,
  files: Readonly<Record<string, string>>,
): IllustrationSources | undefined {
  const found = new Map<Format, { 1?: string; 2?: string }>();
  for (const [path, url] of Object.entries(files)) {
    const parsed = parse(path);
    if (parsed === undefined || parsed.name !== name) continue;
    const entry = found.get(parsed.format) ?? {};
    entry[parsed.density] = url;
    found.set(parsed.format, entry);
  }
  const srcSet = (entry: { 1?: string; 2?: string }) =>
    entry[1] === undefined
      ? undefined
      : entry[2] === undefined
        ? entry[1]
        : `${entry[1]} 1x, ${entry[2]} 2x`;
  const img = (["png", "webp", "avif"] as const).find((format) => found.get(format)?.[1]);
  if (img === undefined) return undefined;
  const imgEntry = found.get(img) ?? {};
  const sources = FORMATS.filter((format) => format !== img && format !== "png").flatMap(
    (format) => {
      const set = srcSet(found.get(format) ?? {});
      return set === undefined ? [] : [{ type: `image/${format}`, srcSet: set }];
    },
  );
  return {
    sources,
    src: imgEntry[1] ?? "",
    srcSet: imgEntry[2] === undefined ? undefined : srcSet(imgEntry),
    ...ILLUSTRATIONS[name],
  };
}
