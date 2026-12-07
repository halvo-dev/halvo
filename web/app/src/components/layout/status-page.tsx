import type { ReactNode } from "react";
import { type BackdropSeed, ContourBackdrop } from "@/components/illustrations/contour-backdrop";
import { Illustration } from "@/components/illustrations/illustration";
import type { IllustrationName } from "@/components/illustrations/illustration-model";
import { BrandLockup } from "@/components/layout/brand-mark";
import { BRAND_NAME } from "@/lib/brand";

/**
 * Full-page message used by the 404 page and the error boundary. TASK-0272:
 * over the page's own contour backdrop; the layer-B illustration sits above
 * the title once its file exists (the backdrop alone until then).
 */
export function StatusPage({
  title,
  description,
  action,
  scene,
}: {
  title: string;
  description: ReactNode;
  action: ReactNode;
  /** The page's backdrop seed and illustration. */
  scene: BackdropSeed & IllustrationName;
}) {
  return (
    <main
      className="mx-auto flex min-h-svh max-w-lg flex-col justify-center gap-4 p-4"
      data-status-page={scene}
    >
      <title>{`${title} · ${BRAND_NAME}`}</title>
      <ContourBackdrop seed={scene} />
      <p className="flex">
        <BrandLockup />
      </p>
      <Illustration name={scene} fallback={null} className="w-full max-w-sm" />
      <h1 className="text-title">{title}</h1>
      <p className="text-sm text-muted-foreground">{description}</p>
      <div>{action}</div>
    </main>
  );
}
