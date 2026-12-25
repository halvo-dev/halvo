import { type ReactNode, useState } from "react";
import { cn } from "@/lib/utils";
import {
  type IllustrationName,
  type IllustrationSources,
  illustrationSources,
} from "./illustration-model";

/**
 * The raster files in `./art/` (docs/design/illustrations.md), as
 * fingerprinted URLs from the build. An empty folder gives an empty map, so
 * every slot shows its fallback until Jonas adds the file.
 */
const ART_FILES: Readonly<Record<string, string>> = import.meta.glob("./art/*.{avif,webp,png}", {
  eager: true,
  query: "?url",
  import: "default",
});

/** Whether the build carries a file for `name` (decides layouts before the image loads). */
export function hasIllustration(name: IllustrationName, files = ART_FILES): boolean {
  return illustrationSources(name, files) !== undefined;
}

/**
 * TASK-0272 AC-04: one illustration slot. Renders the file as a <picture>
 * (AVIF/WebP sources, 1x/2x) with its intrinsic size set, so nothing shifts
 * while it loads; lazy unless `priority` (the sign-in hero). `alt` is empty
 * by default because the text next to it carries the meaning. Without the
 * file, or when it fails to load, the code-native `fallback` stands in.
 */
export function Illustration({
  name,
  fallback,
  priority: priorityProp,
  alt: altProp,
  className,
  files: filesProp,
}: {
  name: IllustrationName;
  fallback: ReactNode;
  /** Load at once with high priority (only the sign-in hero). */
  priority?: boolean;
  alt?: string;
  className?: string;
  /** For tests: the bundled files to choose from. */
  files?: Readonly<Record<string, string>>;
}) {
  const priority = priorityProp ?? false;
  const alt = altProp ?? "";
  const files = filesProp ?? ART_FILES;
  const [failed, setFailed] = useState(false);
  const sources: IllustrationSources | undefined = illustrationSources(name, files);
  if (sources === undefined || failed) return <>{fallback}</>;
  return (
    <picture data-illustration={name} className="contents">
      {sources.sources.map((source) => (
        <source key={source.type} type={source.type} srcSet={source.srcSet} />
      ))}
      <img
        src={sources.src}
        srcSet={sources.srcSet}
        width={sources.width}
        height={sources.height}
        alt={alt}
        loading={priority ? "eager" : "lazy"}
        fetchPriority={priority ? "high" : undefined}
        decoding="async"
        draggable={false}
        onError={() => setFailed(true)}
        // Framed like the dashboard banner. The scenes are night pictures in
        // every theme, so `dark` gives the frame the night hairline and ground.
        className={cn(
          "dark h-auto max-w-full rounded-xl border bg-background select-none forced-colors:hidden",
          className,
        )}
      />
    </picture>
  );
}
