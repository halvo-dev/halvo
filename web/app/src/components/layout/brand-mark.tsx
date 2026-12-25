import { Link } from "@tanstack/react-router";
import { BRAND_NAME } from "@/lib/brand";
import { cn } from "@/lib/utils";

// The Halvo fox (ADR-0040: the final logo is still open). This file is the one
// place the mark is drawn in the app: swap the geometry and the token names
// here (and the static copy in public/favicon.svg, then run
// scripts/brand-icons.mjs) to change the logo everywhere.
//
// Geometry: flat polygons on the 1024 grid of docs/brand/halvo-fox-*-reference.png,
// cropped to the head (viewBox): two halves with a gap down the middle, an ear
// facet and an eye per half, and the nose.
const FOX = {
  viewBox: "120 70 784 890",
  left: "225,82 481,307 481,920 246,676 143,450",
  right: "798,82 543,307 543,920 778,676 880,450",
  earLeft: "246,184 369,327 276,389",
  earRight: "778,184 655,327 748,389",
  eyeLeft: "307,491 430,532 327,573",
  eyeRight: "717,491 594,532 696,573",
  nose: "450,839 573,839 512,941",
} as const;

/**
 * `alpenglow`: direction C "Nachtrelief", the night side and the alpenglow side.
 * `original`: the two-tone fox blue of Jonas's icons (docs/brand/).
 * Both take their colours from the --fox-* tokens in styles.css and follow the theme.
 */
type FoxVariant = "alpenglow" | "original";

type FoxPart = "left" | "right" | "earLeft" | "earRight" | "eye";

const fills: Record<FoxVariant, Record<FoxPart, string>> = {
  alpenglow: {
    left: "fill-fox-shade",
    right: "fill-fox-glow",
    earLeft: "fill-fox-shade-ear",
    earRight: "fill-fox-glow-ear",
    eye: "fill-fox-eye",
  },
  original: {
    left: "fill-fox-original-left",
    right: "fill-fox-original-right",
    earLeft: "fill-fox-original-ear-left",
    earRight: "fill-fox-original-ear-right",
    eye: "fill-fox-original-eye",
  },
};

/** The fox alone, always decorative: the wordmark or the page names the brand. */
export function FoxMark({
  variant: variantProp,
  className,
}: {
  variant?: FoxVariant;
  className?: string | undefined;
}) {
  const variant = variantProp ?? "alpenglow";
  const fill = fills[variant];
  return (
    <svg
      viewBox={FOX.viewBox}
      focusable="false"
      data-slot="fox-mark"
      data-variant={variant}
      aria-hidden="true"
      className={cn("size-[1.375rem] shrink-0", className)}
    >
      <polygon className={fill.left} points={FOX.left} />
      <polygon className={fill.right} points={FOX.right} />
      <polygon className={fill.earLeft} points={FOX.earLeft} />
      <polygon className={fill.earRight} points={FOX.earRight} />
      <polygon className={fill.eye} points={FOX.eyeLeft} />
      <polygon className={fill.eye} points={FOX.eyeRight} />
      <polygon className={fill.eye} points={FOX.nose} />
    </svg>
  );
}

/** The fox and the spaced uppercase wordmark, as plain text (auth, setup and status pages). */
export function BrandLockup({
  size: sizeProp,
  className,
}: {
  size?: "md" | "lg";
  className?: string;
}) {
  const size = sizeProp ?? "md";
  return (
    <span
      data-slot="brand-lockup"
      className={cn(
        "inline-flex items-center",
        size === "lg" ? "gap-3 text-xl" : "gap-2.5 text-base",
        className,
      )}
    >
      <FoxMark className={size === "lg" ? "size-9" : undefined} />
      <span translate="no" className="font-bold tracking-[0.14em] uppercase">
        {BRAND_NAME}
      </span>
    </span>
  );
}

/** The header brand: the lockup as a link to the server list. */
export function BrandMark() {
  return (
    <Link to="/servers" className="flex items-center rounded-md py-1 pr-1.5 text-foreground">
      <BrandLockup size="lg" className="gap-2.5" />
    </Link>
  );
}
