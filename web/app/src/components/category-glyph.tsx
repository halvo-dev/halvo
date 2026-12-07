import type { ReactNode } from "react";
import type { CategoryKind } from "@/components/category-model";
import { cn } from "@/lib/utils";

// TASK-0279: the category of an egg as a terrain glyph in the language of the
// relief vignettes (relief-vignette.tsx): a map symbol in the terrain ink with
// one lit part in the alpenglow, standing on a contour line. No game logos
// (trademarks); the category is always named in text next to it, so the
// glyph is decorative.

const INK = "fill-muted-foreground";
const GLOW = "fill-primary";
const LINE = "fill-none stroke-muted-foreground [stroke-width:1.3] [stroke-linecap:round]";
const GLOW_LINE = "fill-none stroke-primary [stroke-width:1.3] [stroke-linecap:round]";

function GlyphShape({ kind }: { kind: CategoryKind }): ReactNode {
  switch (kind) {
    case "minecraft":
      // A peak with its summit lit (the servers' vignette, small).
      return (
        <>
          <path d="M3.5 16 10 4.5 16.5 16z" className={INK} />
          <path d="m10 4.5-2.1 3.7h4.2z" className={GLOW} />
        </>
      );
    case "proxy":
      // A pass: two peaks and the trail over the saddle between them.
      return (
        <>
          <path d="M1.5 16 6.5 7.5l3.5 5 3.5-6.5 5 10z" className={INK} />
          <path d="M5 17.6c2-2.3 3.4-4.4 5-4.9 1.6.5 3 2.6 5 4.9" className={GLOW_LINE} />
        </>
      );
    case "steam":
      // A mesa: a flat-topped table mountain, its rim lit.
      return (
        <>
          <path d="M2.5 16 6 8.5h8l3.5 7.5z" className={INK} />
          <path d="M6 8.5h8" className={GLOW_LINE} />
        </>
      );
    case "voice":
      // A beacon tower with its signal.
      return (
        <>
          <path d="M8.3 16 9.2 8.5h1.6l.9 7.5z" className={INK} />
          <circle cx="10" cy="6.4" r="1.5" className={GLOW} />
          <path d="M6.6 3.8a4.6 4.6 0 0 0 0 5.2M13.4 3.8a4.6 4.6 0 0 1 0 5.2" className={LINE} />
        </>
      );
    case "bot":
      // A waymarker: a post with a lit sign.
      return (
        <>
          <path d="M8 16.5V4" className={LINE} />
          <path d="M8.7 4.5h7l-2 2.5 2 2.5h-7z" className={GLOW} />
        </>
      );
    case "database":
      // A cairn of three stones.
      return (
        <>
          <ellipse cx="10" cy="14.5" rx="6" ry="2.1" className={INK} />
          <ellipse cx="10" cy="10.4" rx="4.4" ry="1.9" className={INK} />
          <ellipse cx="10" cy="6.7" rx="2.8" ry="1.6" className={GLOW} />
        </>
      );
    case "other":
      // A hill drawn as contours, its top lit.
      return (
        <>
          <path d="M2.5 15.5c1.3-5.2 4.3-8.2 7.5-8.2s6.2 3 7.5 8.2" className={LINE} />
          <path d="M6 15.5c.8-3 2.2-4.6 4-4.6s3.2 1.6 4 4.6" className={LINE} />
          <circle cx="10" cy="14" r="1.4" className={GLOW} />
        </>
      );
  }
}

/** The terrain glyph of a category, 20 px by default; always decorative. */
export function CategoryGlyph({
  kind,
  className,
}: {
  kind: CategoryKind;
  className?: string | undefined;
}) {
  return (
    <svg
      viewBox="0 0 20 20"
      aria-hidden="true"
      focusable="false"
      data-slot="category-glyph"
      data-kind={kind}
      className={cn("size-5 shrink-0", className)}
    >
      <GlyphShape kind={kind} />
      {kind !== "proxy" && <path d="M1.5 18h17" className={cn(LINE, "opacity-50")} />}
    </svg>
  );
}
