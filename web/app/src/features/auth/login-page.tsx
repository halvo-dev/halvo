import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useRouter } from "@tanstack/react-router";
import { FingerprintIcon, LogInIcon } from "lucide-react";
import { SignInScene, signInMainClass } from "@/components/illustrations/sign-in-scene";
import { BrandLockup } from "@/components/layout/brand-mark";
import { buttonVariants } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { oauthProvidersQueryOptions } from "@/features/account/account-queries";
import { authLinkClass } from "@/features/auth/auth-card-page";
import { type LoginStep, STEP_PATH, stepOf } from "@/features/auth/auth-state";
import { FailureAlert, StepButton } from "@/features/auth/factor-ui";
import { useFragmentError } from "@/features/auth/fragment-error";
import { LoginForm } from "@/features/auth/login-form";
import { getPasskeyAssertion, passkeysSupported } from "@/features/auth/webauthn";
import { api, type OAuthProvider, unwrap } from "@/lib/api";
import { BRAND_NAME } from "@/lib/brand";
import { headingFocusClass } from "@/lib/focus";
import { safeNext } from "@/lib/redirect";
import { cn } from "@/lib/utils";

/** The start of an OAuth login: a top-level navigation, the panel answers 302 (D13). */
export function oauthStartHref(provider: Pick<OAuthProvider, "id">): string {
  return `/api/client/auth/oauth/${encodeURIComponent(provider.id)}/start`;
}

/**
 * Continues a sign-in: into the app (only a same-origin `next`), or to the
 * second step or the first-factor setup with `next` kept for afterwards.
 */
export function useContinueSignIn(next: string | undefined) {
  const router = useRouter();
  const queryClient = useQueryClient();
  return async (step: LoginStep) => {
    if (step === "done") {
      // Nothing from a previous session may survive into the new one.
      queryClient.clear();
      await router.navigate({ href: safeNext(next) ?? "/servers", replace: true });
      return;
    }
    const target = safeNext(next);
    await router.navigate({
      to: STEP_PATH[step],
      search: target !== undefined ? { next: target } : {},
      replace: true,
    });
  };
}

/** `/login?next=<route>`: after sign-in, returns to `next` if it is a same-origin path. */
export function LoginPage({ next }: { next: string | undefined }) {
  const { t } = useLingui();
  const continueSignIn = useContinueSignIn(next);
  const oauthError = useFragmentError(["oauth_failed"] as const);
  const providers = useQuery(oauthProvidersQueryOptions);
  const providerList = providers.data?.data ?? [];

  async function passkeyLogin() {
    const options = await unwrap(api.POST("/api/client/auth/passkey/options"));
    const credential = await getPasskeyAssertion(options.public_key);
    const result = await unwrap(
      api.POST("/api/client/auth/passkey/verify", {
        body: { challenge_id: options.challenge_id, credential },
      }),
    );
    await continueSignIn(stepOf(result));
  }

  return (
    // 40rem approximates the ordinary brand + card stack. This fixed reference
    // keeps its top anchor stable while delayed captcha errors grow downward,
    // so inputs do not recenter while someone is typing or aiming at them.
    <main
      className={signInMainClass(
        "flex min-h-svh items-start justify-center px-4 pb-4 pt-[max(1rem,calc((100svh-40rem)/2))]",
      )}
    >
      <SignInScene seed="signin" />
      <title>{`${t`Sign in`} · ${BRAND_NAME}`}</title>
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
                  "text-xl font-[650] tracking-[-0.01em] text-balance",
                  headingFocusClass,
                )}
              >
                <Trans>Sign in to {BRAND_NAME}</Trans>
              </h1>
            </CardTitle>
            <CardDescription>
              <Trans>
                Use the username or email address and the password of your panel account.
              </Trans>
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            {oauthError !== undefined && (
              <FailureAlert title={t`Signing in with the external account did not work`}>
                <p>
                  <Trans>
                    No account here is linked to it, or the sign-in was cancelled or expired. Sign
                    in another way, or ask an admin to set up your account.
                  </Trans>
                </p>
              </FailureAlert>
            )}
            <LoginForm onSignedIn={continueSignIn} />
            {(passkeysSupported() || providerList.length > 0) && (
              <section aria-label={t`Other ways to sign in`} className="flex flex-col gap-3">
                <p className="flex items-center gap-3 text-sm text-muted-foreground before:h-px before:flex-1 before:bg-border after:h-px after:flex-1 after:bg-border">
                  <Trans>or</Trans>
                </p>
                {passkeysSupported() && (
                  <StepButton
                    variant="outline"
                    icon={<FingerprintIcon aria-hidden="true" />}
                    label={t`Sign in with a passkey`}
                    pendingLabel={t`Waiting for your passkey…`}
                    onRun={passkeyLogin}
                    fullWidth
                  />
                )}
                {providerList.length > 0 && (
                  <ul className="flex flex-col gap-2">
                    {providerList.map((provider) => (
                      <li key={provider.id}>
                        <a
                          href={oauthStartHref(provider)}
                          className={cn(
                            buttonVariants({ variant: "outline", size: "wrap" }),
                            "w-full justify-start text-left",
                          )}
                        >
                          <LogInIcon aria-hidden="true" />
                          <span className="min-w-0 break-words">
                            <Trans>Sign in with {provider.name}</Trans>
                          </span>
                        </a>
                      </li>
                    ))}
                  </ul>
                )}
              </section>
            )}
            <div className="flex flex-col gap-1">
              <Link to="/password-reset" className={authLinkClass}>
                <Trans>Forgot your password?</Trans>
              </Link>
              <Link to="/account-setup" className={authLinkClass}>
                <Trans>Setup link expired? Request a new one</Trans>
              </Link>
            </div>
          </CardContent>
        </Card>
      </div>
    </main>
  );
}
