import { useEffect, useState } from "react";
import { cn } from "@/lib/utils";
import {
  type ContourLevel,
  cachedContourField,
  contourField,
  FIELD_HEIGHT,
  FIELD_WIDTH,
} from "./contour-field";

/** Seeds of the pages that carry a backdrop: each page keeps its own map. */
export type BackdropSeed = "signin" | "auth" | "setup" | "not-found" | "error" | "maintenance";

/** Runs `work` when the main thread is idle (a short timeout where there is no idle callback). */
function whenIdle(work: () => void): () => void {
  if (typeof window.requestIdleCallback === "function") {
    const id = window.requestIdleCallback(work, { timeout: 600 });
    return () => window.cancelIdleCallback(id);
  }
  const id = window.setTimeout(work, 50);
  return () => window.clearTimeout(id);
}

/**
 * TASK-0272 AC-01: the topographic line field behind sign-in, the setup
 * wizard and the status pages. Decorative (aria-hidden, no pointer events),
 * drawn in `currentColor` from the tokens, so it follows the theme.
 *
 * Cost: the page paints first; the lines are computed afterwards in an idle
 * callback (one short task, cached per seed) and fade in while the terrain
 * drifts once into place (4.5 s, under the 5 s of WCAG 2.2.2, then it rests).
 * The drift moves only the SVG element's `transform` (a composited layer: no
 * repaint, no layout). The wrapper is `fixed` and out of flow, so it never
 * shifts the layout. Reduced motion: no drift and no fade.
 */
export function ContourBackdrop({ seed, className }: { seed: BackdropSeed; className?: string }) {
  const [field, setField] = useState<{ seed: string; levels: readonly ContourLevel[] }>();
  const levels = field?.seed === seed ? field.levels : cachedContourField(seed);
  useEffect(() => {
    if (cachedContourField(seed) !== undefined && field?.seed === seed) return;
    return whenIdle(() => setField({ seed, levels: contourField(seed) }));
  }, [seed, field]);
  return (
    <div
      aria-hidden="true"
      data-contour-backdrop={seed}
      data-ready={levels !== undefined ? "" : undefined}
      className={cn(
        "contour-backdrop pointer-events-none fixed inset-0 -z-10 overflow-hidden",
        className,
      )}
    >
      <svg
        viewBox={`0 0 ${FIELD_WIDTH} ${FIELD_HEIGHT}`}
        preserveAspectRatio="xMidYMid slice"
        aria-hidden="true"
        focusable="false"
        className={cn(
          "absolute -top-[4%] -left-[4%] h-[108%] w-[108%] transition-opacity duration-700 ease-out",
          levels === undefined ? "opacity-0" : "contour-drift opacity-100",
        )}
      >
        {levels?.map(({ level, index, d }) => (
          <path
            key={level}
            d={d}
            vectorEffect="non-scaling-stroke"
            className={cn("fill-none", index ? "contour-index" : "contour-line")}
          />
        ))}
      </svg>
    </div>
  );
}
