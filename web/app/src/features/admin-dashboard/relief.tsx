import { RELIEF_SIZE, RING_COUNT, ringPoints } from "@/features/admin-dashboard/relief-model";
import { cn } from "@/lib/utils";

/** Ring indexes, outermost first. */
const RINGS = Array.from({ length: RING_COUNT }, (_, index) => index);

/**
 * TASK-0272 AC-03: when the load changes, the rings light or go dark one
 * after the other from the coast inwards (200 ms each, 30 ms apart), so the
 * relief eases to the new value instead of jumping. Colour and opacity only;
 * reduced motion makes it instant.
 */
const RING_DELAYS = [
  "delay-0",
  "delay-30",
  "delay-60",
  "delay-90",
  "delay-120",
  "delay-150",
  "delay-180",
  "delay-210",
] as const;

/** The ghost rings dim from the summit outwards (innermost first, 60 ms apart). */
const GHOST_DELAYS = [
  "delay-0",
  "delay-360",
  "delay-300",
  "delay-240",
  "delay-180",
  "delay-120",
  "delay-60",
  "delay-0",
] as const;

/**
 * One node as terrain: eight fixed rings, the lit ones in alpenglow; one
 * dashed ring without data. Shared by the dashboard relief row and the node
 * cards (TASK-0298, was two copies).
 */
export function Relief({
  seed,
  rings,
  quiet: quietProp,
  ghost: ghostProp,
  className,
}: {
  seed: number;
  rings: number | undefined;
  /** Without data but not a fault (a node waiting for enrollment): a neutral outline. */
  quiet?: boolean;
  /**
   * TASK-0455 (Nachtwache): without data, the inner rings stay as faint
   * dotted ghosts of the terrain, so a silent node keeps its shape. They go
   * dark from the summit outwards once, when the relief first appears.
   */
  ghost?: boolean;
  className?: string;
}) {
  const quiet = quietProp ?? false;
  const ghost = ghostProp ?? false;
  const top = RELIEF_SIZE * 0.07;
  const height = RELIEF_SIZE * 0.86;
  const center = RELIEF_SIZE / 2;
  return (
    <svg
      viewBox={`0 ${top.toFixed(0)} ${RELIEF_SIZE} ${height.toFixed(0)}`}
      aria-hidden="true"
      focusable="false"
      data-rings={rings ?? "none"}
      className={cn("block h-auto w-full", className)}
    >
      {RINGS.map((index) => {
        if (rings === undefined) {
          if (ghost && index > 0) {
            return (
              <polygon
                key={index}
                data-ring="ghost"
                points={ringPoints(index, seed)}
                className={cn(
                  "fill-none stroke-muted-foreground/45 [stroke-dasharray:1.5_3] [stroke-width:1.1]",
                  "transition-[stroke] duration-700 ease-out starting:stroke-primary motion-reduce:transition-none",
                  GHOST_DELAYS[index],
                )}
              />
            );
          }
          return index === 0 ? (
            <polygon
              key={index}
              points={ringPoints(index, seed)}
              className={cn(
                "fill-none opacity-80 [stroke-dasharray:3_4] [stroke-width:1.1]",
                quiet ? "stroke-neutral-solid" : "stroke-danger-solid",
              )}
            />
          ) : null;
        }
        const lit = index < rings;
        return (
          <polygon
            key={index}
            points={ringPoints(index, seed)}
            className={cn(
              "fill-none transition-[stroke,opacity,stroke-width] duration-200 ease-out motion-reduce:transition-none",
              RING_DELAYS[index],
              lit
                ? index >= 4
                  ? "stroke-primary [stroke-width:1.5]"
                  : "stroke-primary opacity-80 [stroke-width:1.3]"
                : "stroke-border-strong [stroke-width:1.1]",
            )}
          />
        );
      })}
      {rings !== undefined && (
        <path
          d={`M${center - 4} ${center + 3} ${center} ${center - 4} ${center + 4} ${center + 3}z`}
          className="fill-foreground"
        />
      )}
    </svg>
  );
}

/** The rings a loading relief draws: every other contour, from the coast in. */
const SKELETON_RINGS = [0, 2, 4] as const;

/**
 * TASK-0434 AC-06 (research G8): a relief that is still loading. It keeps the
 * terrain's contour shape (three faint rings, no summit) so loading never
 * reads as the dashed "no data" outline or a filled disc. The skeleton pulse,
 * off under reduced motion; decorative, the caller says "Loading…" in text.
 */
export function ReliefSkeleton({ seed, className }: { seed: number; className?: string }) {
  const top = RELIEF_SIZE * 0.07;
  const height = RELIEF_SIZE * 0.86;
  return (
    <svg
      viewBox={`0 ${top.toFixed(0)} ${RELIEF_SIZE} ${height.toFixed(0)}`}
      aria-hidden="true"
      focusable="false"
      data-rings="loading"
      className={cn(
        "block h-auto w-full animate-pulse [animation-duration:1.6s] motion-reduce:animate-none",
        className,
      )}
    >
      {SKELETON_RINGS.map((index) => (
        <polygon
          key={index}
          points={ringPoints(index, seed)}
          className="fill-none stroke-border-strong opacity-70 [stroke-width:1.1]"
        />
      ))}
    </svg>
  );
}
