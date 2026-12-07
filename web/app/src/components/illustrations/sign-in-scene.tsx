import { cn } from "@/lib/utils";
import { type BackdropSeed, ContourBackdrop } from "./contour-backdrop";
import { hasIllustration, Illustration } from "./illustration";

/** Whether the build carries the sign-in hero (layer B); decided once, at build time. */
const HERO = hasIllustration("hero-signin");

/**
 * TASK-0272: the ground of the sign-in and auth pages. Always the contour
 * backdrop; once `hero-signin` exists, the hero fills the right half on wide
 * screens (loaded at once: it is the page's largest picture) and the card
 * moves to the left half (`signInMainClass`).
 */
export function SignInScene({ seed }: { seed: BackdropSeed }) {
  return (
    <>
      <ContourBackdrop seed={seed} />
      {HERO && (
        <div
          aria-hidden="true"
          className="pointer-events-none fixed inset-y-0 right-0 -z-10 hidden w-1/2 lg:block"
        >
          <Illustration
            name="hero-signin"
            priority
            fallback={null}
            className="h-full w-full object-cover object-[18%_50%] [mask-image:linear-gradient(to_right,transparent,black_18%)]"
          />
        </div>
      )}
    </>
  );
}

/** Classes for the page's <main>: the left half on wide screens when the hero is there. */
export function signInMainClass(className: string): string {
  return cn(className, HERO && "lg:w-1/2");
}
