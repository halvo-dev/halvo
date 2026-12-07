import type { ReactNode } from "react";
import { SignInScene, signInMainClass } from "@/components/illustrations/sign-in-scene";
import { BrandLockup } from "@/components/layout/brand-mark";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { BRAND_NAME } from "@/lib/brand";
import { headingFocusClass } from "@/lib/focus";
import { cn } from "@/lib/utils";

/** A standalone text link on the auth pages, with a 24 px target (WCAG 2.5.8). */
export const authLinkClass =
  "inline-flex min-h-6 items-center self-start text-sm font-medium text-primary underline-offset-3 hover:underline";

/**
 * The frame of the public auth pages (password reset, account setup): the
 * brand, one card with the page's `<h1>` and the content, like the login page.
 */
export function AuthCardPage({
  title,
  description,
  children,
}: {
  title: string;
  description?: ReactNode;
  children: ReactNode;
}) {
  return (
    <main className={signInMainClass("flex min-h-svh items-center justify-center p-4")}>
      <SignInScene seed="auth" />
      <title>{`${title} · ${BRAND_NAME}`}</title>
      <div className="flex w-full max-w-sm flex-col gap-6">
        <p className="flex justify-center">
          <BrandLockup size="lg" />
        </p>
        <Card>
          <CardHeader>
            <CardTitle>
              <h1
                tabIndex={-1}
                className={cn(
                  "text-xl font-[650] tracking-[-0.01em] text-balance break-words",
                  headingFocusClass,
                )}
              >
                {title}
              </h1>
            </CardTitle>
            {description !== undefined && <CardDescription>{description}</CardDescription>}
          </CardHeader>
          <CardContent>{children}</CardContent>
        </Card>
      </div>
    </main>
  );
}
