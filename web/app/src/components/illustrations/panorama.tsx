import type { ReactNode } from "react";
import valley960 from "@/assets/alpenglow/valley-960.webp";
import valley1448 from "@/assets/alpenglow/valley-1448.webp";
import valley2172 from "@/assets/alpenglow/valley-2172.webp";
import { useHighContrast } from "@/lib/theme";
import { cn } from "@/lib/utils";
import "./panorama.css";

// The Alpenglow panorama: the fox above the valley at dusk. It shows on the
// dashboard (PanoramaBanner) and behind sign-in and setup (PanoramaScene),
// nowhere else. Always decorative: `alt=""`, and the ground colour under it
// keeps the text readable while the picture loads or when it is missing.
// Crops, scrims and the high-contrast modes are in panorama.css.

const SRC_SET = `${valley960} 960w, ${valley1448} 1448w, ${valley2172} 2172w`;

/**
 * The picture is 3:1 and covers its box, so its drawn width follows the box's
 * width or three times its height. On phones `sizes` names less than that on
 * purpose: a 3x screen then takes the 1448 px file (44 kB), not the largest one.
 */
const SIZES = {
  banner:
    "(max-width: 580px) 420px, (max-width: 1080px) 94vw, (max-width: 1649px) calc(94vw - 210px), 1500px",
  scene: "(max-width: 580px) 50vh, max(100vw, 300vh)",
} as const;

function PanoramaImage({ sizes }: { sizes: string }) {
  return (
    <img
      src={valley1448}
      srcSet={SRC_SET}
      sizes={sizes}
      width={2172}
      height={724}
      alt=""
      decoding="async"
      // The largest paint of every page that shows it.
      fetchPriority="high"
      draggable={false}
      className="panorama-image"
    />
  );
}

/**
 * The dashboard's opening panel: the panorama in a rounded panel with the
 * children on the scrimmed left side. The panel is a dark surface in every
 * theme (`dark` scopes the tokens), so `text-foreground`, `text-success`,
 * buttons and focus rings inside it pick their dark values by themselves.
 */
export function PanoramaBanner({
  className,
  children,
}: {
  className?: string;
  children?: ReactNode;
}) {
  // The high-contrast dark tokens need both classes on one element.
  const highContrast = useHighContrast();
  return (
    <div
      data-slot="panorama-banner"
      className={cn("panorama-banner dark text-foreground", highContrast && "klarsicht", className)}
    >
      <PanoramaImage sizes={SIZES.banner} />
      <div aria-hidden="true" className="panorama-scrim" />
      <div className="panorama-content">{children}</div>
    </div>
  );
}

export type PanoramaCrop = "sign-in" | "fox" | "calm";

/**
 * The full-page ground of sign-in and setup, fixed behind the content. `calm`
 * is the setup wizard's crop: its panel covers the fox, so the mountains stand alone.
 * `sign-in` is the fox in a lower band on phones, above the tall sign-in card.
 */
export function PanoramaScene({ crop: cropProp }: { crop?: PanoramaCrop }) {
  const crop = cropProp ?? "fox";
  return (
    <div aria-hidden="true" data-slot="panorama-scene" data-crop={crop} className="panorama-scene">
      <PanoramaImage sizes={SIZES.scene} />
      <div className="panorama-scrim" />
    </div>
  );
}
