// TASK-0272 AC-03 (mockup C `console.html`): a thin elevation profile of the
// recent CPU load in the console's header bar, from the same `stats` frames
// as the live charts (no extra request). Decorative: the CPU chart above has
// the numbers and their text alternative. It never animates; a new sample
// redraws the ridge.
import type { StatsSample } from "@/features/console/use-console";
import { cn } from "@/lib/utils";

const W = 200;
const H = 20;
/** At most this many steps along the ridge, however many samples there are. */
const STEPS = 120;

type CpuSample = Pick<StatsSample, "at" | "cpu_usage_permille">;

/**
 * The highest sample of every `step` of time. The steps are fixed in time, not
 * counted from the newest sample, so a summit keeps its shape as it moves on.
 */
function highestPerStep(samples: readonly CpuSample[], step: number): CpuSample[] {
  const kept: CpuSample[] = [];
  let current: number | undefined;
  for (const sample of samples) {
    const last = kept[kept.length - 1];
    const slot = Math.floor(sample.at / step);
    if (last === undefined || slot !== current) kept.push(sample);
    else if (sample.cpu_usage_permille > last.cpu_usage_permille) kept[kept.length - 1] = sample;
    current = slot;
  }
  return kept;
}

/**
 * The ridge line and the filled area under it over the window, as SVG path
 * data; undefined with fewer than two samples. 100 % (one core) is the top
 * unless a sample goes higher.
 */
export function profilePaths(
  samples: readonly CpuSample[],
  end: number,
  windowMs: number,
): { line: string; area: string } | undefined {
  const start = end - windowMs;
  const visible = samples.filter((sample) => sample.at >= start && sample.at <= end);
  if (visible.length < 2 || windowMs <= 0) return undefined;
  const top = Math.max(1000, ...visible.map((sample) => sample.cpu_usage_permille));
  const points = highestPerStep(visible, windowMs / STEPS).map((sample) => {
    const x = ((sample.at - start) / windowMs) * W;
    const y = H - 1 - (Math.max(0, sample.cpu_usage_permille) / top) * (H - 3);
    return `${x.toFixed(1)} ${y.toFixed(1)}`;
  });
  const first = points[0]?.split(" ")[0] ?? "0";
  const last = points[points.length - 1]?.split(" ")[0] ?? `${W}`;
  const line = `M${points.join("L")}`;
  return { line, area: `${line}L${last} ${H}L${first} ${H}Z` };
}

export function CpuProfile({
  samples,
  windowMs,
  stale,
  className,
}: {
  samples: readonly StatsSample[];
  windowMs: number;
  /** Not connected: the ridge is drawn in the quiet neutral, not the accent. */
  stale: boolean;
  className?: string;
}) {
  const end = samples[samples.length - 1]?.at ?? 0;
  const paths = profilePaths(samples, end, windowMs);
  return (
    <svg
      viewBox={`0 0 ${W} ${H}`}
      preserveAspectRatio="none"
      aria-hidden="true"
      focusable="false"
      data-cpu-profile={paths === undefined ? "empty" : "ridge"}
      className={cn("block h-5", className)}
    >
      {/* The ground line stays when there is nothing yet: a flat horizon, not a gap. */}
      <path
        d={`M0 ${H - 0.5}H${W}`}
        vectorEffect="non-scaling-stroke"
        className="fill-none stroke-border-strong [stroke-dasharray:2_3]"
      />
      {paths !== undefined && (
        <>
          <path
            d={paths.area}
            className={cn(stale ? "fill-neutral-solid/15" : "fill-primary/15")}
          />
          <path
            d={paths.line}
            vectorEffect="non-scaling-stroke"
            className={cn(
              "fill-none [stroke-linejoin:round] [stroke-width:1.25]",
              stale ? "stroke-neutral-solid" : "stroke-primary",
            )}
          />
        </>
      )}
    </svg>
  );
}
