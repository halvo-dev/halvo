import type { ReactNode } from "react";
import { type PanoramaCrop, PanoramaScene } from "@/components/illustrations/panorama";
import { BrandLockup } from "@/components/layout/brand-mark";
import { BRAND_NAME } from "@/lib/brand";
import { headingFocusClass } from "@/lib/focus";
import { cn } from "@/lib/utils";

/** A standalone text link on the auth pages, with a 24 px target (WCAG 2.5.8), 44 px on touch. */
export const authLinkClass =
  "inline-flex min-h-6 items-center self-start text-left text-sm font-medium text-primary underline-offset-3 hover:underline pointer-coarse:min-h-11";

/**
 * The frame of every public auth page: the panorama fills the page, the brand,
 * the page's `<h1>` and the content sit on one card. Wide screens put the card
 * on the left under the scrim, up to 780 px it is centred, and on phones it
 * stands at the bottom with the picture above it. A card taller than the
 * window scrolls with the page.
 */
export function AuthCardPage({
  title,
  documentTitle: documentTitleProp,
  description,
  crop: cropProp,
  stableTop: stableTopProp,
  children,
}: {
  title: ReactNode;
  /** The document title; needed when `title` is not a string. */
  documentTitle?: string;
  description?: ReactNode;
  /** The sign-in steps show the fox, every other page the calmer crop. */
  crop?: PanoramaCrop;
  /**
   * Keeps the card's top edge where it is when the content grows, for a form
   * whose late errors must not move the inputs under someone's hands.
   */
  stableTop?: boolean;
  children: ReactNode;
}) {
  const stableTop = stableTopProp ?? false;
  const documentTitle = documentTitleProp ?? (typeof title === "string" ? title : undefined);
  return (
    <main
      className={cn(
        "flex min-h-svh flex-col items-center px-[4.5vw] pb-8 min-[781px]:items-start min-[781px]:pl-[10vw]",
        // 42rem approximates the sign-in card, see `stableTop`.
        stableTop
          ? "pt-[max(20svh,calc(100svh-42rem))] min-[581px]:pt-[max(2rem,calc((100svh-42rem)/2))]"
          : "justify-end pt-[28svh] min-[581px]:justify-center min-[581px]:pt-8",
      )}
    >
      <PanoramaScene crop={cropProp ?? "calm"} />
      {documentTitle !== undefined && <title>{`${documentTitle} · ${BRAND_NAME}`}</title>}
      <div data-slot="auth-card" className="panorama-card w-full max-w-[420px]">
        <p className="mb-5 flex min-[581px]:mb-8">
          <BrandLockup size="lg" />
        </p>
        <h1
          tabIndex={-1}
          className={cn(
            "text-[1.6875rem] leading-tight font-[650] tracking-[-0.04em] text-balance break-words",
            headingFocusClass,
          )}
        >
          {title}
        </h1>
        {description !== undefined && (
          <div className="mt-2 text-sm text-muted-foreground">{description}</div>
        )}
        {/* The form is the page: its fields are a step taller than in the app. */}
        <div className="mt-5 [&_[data-slot=input]]:h-11">{children}</div>
      </div>
    </main>
  );
}
