import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useRouter } from "@tanstack/react-router";
import { FingerprintIcon, LogInIcon } from "lucide-react";
import { buttonVariants } from "@/components/ui/button";
import { oauthProvidersQueryOptions } from "@/features/account/account-queries";
import {
  markSignInWithoutTarget,
  startPageAfterSignIn,
  takeSignInMark,
} from "@/features/account/applied-preferences";
import { AuthCardPage, authLinkClass } from "@/features/auth/auth-card-page";
import { type LoginStep, STEP_PATH, stepOf } from "@/features/auth/auth-state";
import { FailureAlert, StepButton } from "@/features/auth/factor-ui";
import { useFragmentError } from "@/features/auth/fragment-error";
import { LoginForm } from "@/features/auth/login-form";
import { getPasskeyAssertion, passkeysSupported } from "@/features/auth/webauthn";
import { api, type OAuthProvider, unwrap } from "@/lib/api";
import { BRAND_NAME } from "@/lib/brand";
import { safeNext } from "@/lib/redirect";
import { cn } from "@/lib/utils";

/** The start of an OAuth login: a top-level navigation, the panel answers 302 (D13). */
export function oauthStartHref(provider: Pick<OAuthProvider, "id">): string {
  return `/api/client/auth/oauth/${encodeURIComponent(provider.id)}/start`;
}

/**
 * The page the user asked for before the sign-in: a same-origin `next`
 * (`safeNext` alone decides that). "/" is none, it only forwards.
 */
function targetOf(next: string | undefined): string | undefined {
  const target = safeNext(next);
  if (target === undefined) return undefined;
  return new URL(target, window.location.origin).pathname === "/" ? undefined : target;
}

/**
 * The pages of other panels that integrations link to. The panel, not the app,
 * knows which page of Halvo shows the same object, so it is asked again after
 * the sign-in (SPEC-0016 D36).
 */
const PANEL_LINK =
  /^\/(?:server\/|admin\/servers\/view\/|admin\/users\/view\/|admin\/servers\/[^/]+\/edit(?:[?#]|$))/;

/**
 * Continues a sign-in: into the app (the page asked for, else the account's
 * start page), or to the second step or the first-factor setup with `next`
 * kept for afterwards.
 */
export function useContinueSignIn(next: string | undefined) {
  const router = useRouter();
  const queryClient = useQueryClient();
  return async (step: LoginStep) => {
    if (step === "done") {
      // Nothing from a previous session may survive into the new one.
      queryClient.clear();
      takeSignInMark();
      const href = targetOf(next) ?? (await startPageAfterSignIn(queryClient));
      await router.navigate({ href, replace: true, reloadDocument: PANEL_LINK.test(href) });
      return;
    }
    const target = targetOf(next);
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
    <AuthCardPage
      title={<Trans>Sign in to {BRAND_NAME}</Trans>}
      documentTitle={t`Sign in`}
      description={
        <Trans>Use the username or email address and the password of your panel account.</Trans>
      }
      crop="sign-in"
      // Delayed captcha errors grow the card downward, never under the pointer.
      stableTop
    >
      <div className="flex flex-col gap-4">
        {oauthError !== undefined && (
          <FailureAlert title={t`Signing in with the external account did not work`}>
            <p>
              <Trans>
                No account here is linked to it, or the sign-in was cancelled or expired. Sign in
                another way, or ask an admin to set up your account.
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
                      onClick={() => {
                        if (targetOf(next) === undefined) markSignInWithoutTarget();
                        else takeSignInMark();
                      }}
                      className={cn(
                        buttonVariants({ variant: "outline", size: "wrap" }),
                        "w-full justify-start text-start",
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
      </div>
    </AuthCardPage>
  );
}
