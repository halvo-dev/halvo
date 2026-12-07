// TASK-0286 (P-01): the category glyphs of the activity timeline, drawn in
// the map-symbol language of the state marks (state-mark.tsx): small, flat,
// one stroke weight, distinct in greyscale. Always decorative; the sentence
// names what happened.

import type { ActivityCategory } from "@/features/activity/activity-timeline-model";
import { cn } from "@/lib/utils";

export function ActivityGlyph({
  category,
  failure: failureProp,
  className,
}: {
  category: ActivityCategory;
  /** A failure or security warning: the glyph turns into the crossed square of the error mark. */
  failure?: boolean;
  className?: string;
}) {
  const failure = failureProp ?? false;
  return (
    <svg
      viewBox="0 0 16 16"
      aria-hidden="true"
      focusable="false"
      data-glyph={failure ? "failure" : category}
      className={cn(
        "size-4 shrink-0",
        failure ? "text-danger-solid" : "text-muted-foreground",
        className,
      )}
      fill="none"
      stroke="currentColor"
      strokeWidth="1.5"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      {failure ? (
        <>
          <rect x="2.75" y="2.75" width="10.5" height="10.5" rx="1.5" />
          <path d="M5.5 5.5l5 5M10.5 5.5l-5 5" />
        </>
      ) : category === "power" ? (
        // A summit with its peak marker: the server's run state.
        <>
          <path d="M1.75 13.25 6.5 5.5l2.5 4 1.75-2.5 3.5 6.25z" />
          <circle cx="6.5" cy="2.5" r="0.9" fill="currentColor" stroke="none" />
        </>
      ) : category === "files" ? (
        // A map sheet with a folded corner.
        <>
          <path d="M3.75 1.75h5.5l3 3v9.5h-8.5z" />
          <path d="M9.25 1.75v3h3M6 8.5h4M6 11h3" />
        </>
      ) : category === "backup" ? (
        // A stack of layers: copies of the terrain.
        <>
          <path d="M8 2.25 13.75 5 8 7.75 2.25 5z" />
          <path d="M2.25 8 8 10.75 13.75 8M2.25 11 8 13.75 13.75 11" />
        </>
      ) : category === "access" ? (
        // A gate: who may pass.
        <>
          <circle cx="8" cy="5.25" r="2.5" />
          <path d="M3 13.75c.6-2.6 2.6-4 5-4s4.4 1.4 5 4" />
        </>
      ) : (
        // A survey marker: a setting that was adjusted.
        <>
          <path d="M2.25 4.75h11.5M2.25 11.25h11.5" />
          <circle cx="5.5" cy="4.75" r="1.6" fill="var(--card)" />
          <circle cx="10.5" cy="11.25" r="1.6" fill="var(--card)" />
        </>
      )}
    </svg>
  );
}
