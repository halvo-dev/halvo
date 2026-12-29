// `/login/mfa` (SPEC-0009 D1, D7, D38; AC-15): the second step of a sign-in.
// Only the factor kinds the user has are offered, plus a recovery code; the
// pending session lives at most 10 minutes, after which the user signs in again.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { FingerprintIcon } from "lucide-react";
import { type ReactNode, useEffect, useId, useRef, useState } from "react";
import { Button, buttonVariants } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { AuthCardPage, authLinkClass } from "@/features/auth/auth-card-page";
import { AuthOutcome } from "@/features/auth/auth-outcome";
import {
  type AuthProbe,
  authStateQueryOptions,
  isExpiredStep,
  type LoginStep,
  stepOf,
} from "@/features/auth/auth-state";
import { CodeForm, PendingExpiry, StepButton } from "@/features/auth/factor-ui";
import { useContinueSignIn } from "@/features/auth/login-page";
import { useSignOut } from "@/features/auth/use-sign-out";
import { getPasskeyAssertion, passkeysSupported } from "@/features/auth/webauthn";
import { checkboxClass } from "@/features/eggs/form-fields";
import { api, type LoginResult, type MfaFactorKind, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";

type Method = MfaFactorKind | "recovery";

/**
 * The state probe of the step pages: loading and error states, the "ended"
 * outcome without a session, and the forward to the right page for any other
 * state. `render` gets the probe only in the state the page is for.
 */
export function StepGate({
  title,
  expected,
  next,
  render,
}: {
  title: string;
  expected: "mfa_pending" | "mfa_setup_required";
  next: string | undefined;
  render: (state: Exclude<AuthProbe, { state: "none" }>) => ReactNode;
}) {
  const { t, i18n } = useLingui();
  // Always a fresh probe: a cached state of an earlier page must not decide the step.
  const probe = useQuery({ ...authStateQueryOptions, refetchOnMount: "always" });
  const continueSignIn = useContinueSignIn(next);
  const data = probe.isFetchedAfterMount ? probe.data : undefined;
  const forward: LoginStep | undefined =
    data === undefined || data.state === "none" || data.state === expected
      ? undefined
      : stepOf(data);
  const forwarded = useRef(false);
  useEffect(() => {
    if (forward === undefined || forwarded.current) return;
    forwarded.current = true;
    void continueSignIn(forward);
  }, [forward, continueSignIn]);

  if (probe.isPending || (!probe.isFetchedAfterMount && !probe.isError)) {
    return (
      <AuthCardPage title={title} crop="fox">
        <div aria-busy="true" className="flex flex-col gap-3">
          <p role="status" className="sr-only">
            {t`Loading the sign-in step…`}
          </p>
          <Skeleton className="h-10 w-full" />
          <Skeleton className="h-24 w-full" />
        </div>
      </AuthCardPage>
    );
  }
  if (probe.isError) {
    return (
      <AuthCardPage title={title} crop="fox">
        <div className="flex flex-col gap-4">
          <AuthOutcome tone="problem" title={t`The sign-in step could not be loaded`} focus={false}>
            <p>{failureText(i18n, probe.error, t`Check your connection and try again.`)}</p>
          </AuthOutcome>
          <Button variant="outline" className="self-start" onClick={() => void probe.refetch()}>
            <Trans>Try again</Trans>
          </Button>
        </div>
      </AuthCardPage>
    );
  }
  if (data === undefined || data.state === "none") return <StepEnded title={title} first />;
  if (data.state !== expected) {
    return (
      <AuthCardPage title={title} crop="fox">
        <p role="status" className="text-sm text-muted-foreground">
          {t`Continuing…`}
        </p>
      </AuthCardPage>
    );
  }
  return render(data);
}

/** The pending session is gone (expired, replaced or signed out): sign in again. */
export function StepEnded({ title, first = false }: { title: string; first?: boolean }) {
  const { t } = useLingui();
  return (
    <AuthCardPage title={title} crop="fox">
      <div className="flex flex-col gap-5">
        <AuthOutcome tone="problem" title={t`This sign-in step has ended`} focus={!first}>
          <p>
            <Trans>
              For your security the second step of a sign-in is open for 10 minutes only. Please
              sign in again.
            </Trans>
          </p>
        </AuthOutcome>
        <Link to="/login" className={buttonVariants({ className: "w-full" })}>
          <Trans>Sign in again</Trans>
        </Link>
      </div>
    </AuthCardPage>
  );
}

/** "Sign in with another account": ends the pending session. */
export function CancelSignIn() {
  const signOut = useSignOut();
  return (
    <div className="flex flex-col gap-1">
      <button
        type="button"
        className={`${authLinkClass} cursor-pointer aria-busy:cursor-progress aria-disabled:opacity-55`}
        aria-busy={signOut.pending}
        aria-disabled={signOut.pending}
        onClick={() => void signOut.signOut()}
      >
        <Trans>Cancel and sign in with another account</Trans>
      </button>
      {signOut.failures > 0 && (
        <p key={signOut.failures} role="alert" className="text-sm text-destructive">
          <Trans>Cancelling failed. Check your connection and try again.</Trans>
        </p>
      )}
    </div>
  );
}

export function MfaPage({ next }: { next: string | undefined }) {
  const { t } = useLingui();
  const title = t`Confirm it is you`;
  const [ended, setEnded] = useState(false);
  if (ended) return <StepEnded title={title} />;
  return (
    <StepGate
      title={title}
      expected="mfa_pending"
      next={next}
      render={(state) => (
        <AuthCardPage
          crop="fox"
          title={title}
          description={
            <Trans>Your password was correct. Now confirm the sign-in with a second factor.</Trans>
          }
        >
          <MfaChallenge
            factors={state.factors}
            pendingExpiresAt={state.pending_expires_at}
            next={next}
            onEnded={() => setEnded(true)}
          />
        </AuthCardPage>
      )}
    />
  );
}

const ORDER: readonly MfaFactorKind[] = ["totp", "passkey", "email"];

function MfaChallenge({
  factors,
  pendingExpiresAt,
  next,
  onEnded,
}: {
  factors: readonly MfaFactorKind[];
  pendingExpiresAt: string | null;
  next: string | undefined;
  onEnded: () => void;
}) {
  const { t } = useLingui();
  const id = useId();
  const continueSignIn = useContinueSignIn(next);
  const offered: Method[] = [
    ...ORDER.filter(
      (kind) => factors.includes(kind) && (kind !== "passkey" || passkeysSupported()),
    ),
    "recovery",
  ];
  const [method, setMethod] = useState<Method>(offered[0] ?? "recovery");
  const [emailSent, setEmailSent] = useState(false);

  /** Runs one verify request; an ended pending session switches to the outcome. */
  async function verify(request: () => Promise<LoginResult>) {
    try {
      const result = await request();
      await continueSignIn(stepOf(result));
    } catch (error) {
      if (isExpiredStep(error)) {
        onEnded();
        return;
      }
      throw error;
    }
  }

  function label(kind: Method): string {
    switch (kind) {
      case "totp":
        return t`Code from your authenticator app`;
      case "passkey":
        return t`Passkey`;
      case "email":
        return t`Code by email`;
      case "recovery":
        return t`Recovery code`;
    }
  }

  return (
    <div className="flex min-w-0 flex-col gap-5">
      {offered.length > 1 && (
        <fieldset className="flex min-w-0 flex-col gap-2">
          <legend className="mb-1 text-sm font-medium">
            <Trans>How do you want to confirm?</Trans>
          </legend>
          {offered.map((kind) => (
            <label
              key={kind}
              htmlFor={`${id}-${kind}`}
              className="flex min-h-6 w-fit cursor-pointer items-center gap-2 text-sm leading-snug"
            >
              <input
                id={`${id}-${kind}`}
                type="radio"
                name="method"
                value={kind}
                className={checkboxClass}
                checked={method === kind}
                onChange={() => setMethod(kind)}
              />
              {label(kind)}
            </label>
          ))}
        </fieldset>
      )}
      {method === "totp" && (
        <CodeForm
          fullWidth
          key="totp"
          kind="totp"
          label={t`6-digit code`}
          hint={<Trans>Open your authenticator app and enter the current code.</Trans>}
          submitLabel={t`Confirm`}
          pendingLabel={t`Checking…`}
          onSubmit={(code) =>
            verify(() => unwrap(api.POST("/api/client/auth/mfa/totp", { body: { code } })))
          }
        />
      )}
      {method === "passkey" && (
        <StepButton
          fullWidth
          icon={<FingerprintIcon aria-hidden="true" />}
          label={t`Use passkey`}
          pendingLabel={t`Waiting for your passkey…`}
          onRun={() =>
            verify(async () => {
              const options = await unwrap(api.POST("/api/client/auth/mfa/passkey/options"));
              const credential = await getPasskeyAssertion(options.public_key);
              return unwrap(
                api.POST("/api/client/auth/mfa/passkey/verify", {
                  body: { challenge_id: options.challenge_id, credential },
                }),
              );
            })
          }
        />
      )}
      {method === "email" && (
        <div className="flex min-w-0 flex-col gap-4">
          <StepButton
            fullWidth
            variant={emailSent ? "outline" : "default"}
            label={emailSent ? t`Send a new code` : t`Send code by email`}
            pendingLabel={t`Sending…`}
            onRun={async () => {
              try {
                await unwrap(api.POST("/api/client/auth/mfa/email/request"));
              } catch (error) {
                if (isExpiredStep(error)) return onEnded();
                throw error;
              }
              setEmailSent(true);
            }}
          />
          {emailSent && (
            <CodeForm
              fullWidth
              kind="email"
              label={t`8-digit code from the email`}
              hint={
                <Trans>The code is valid for 10 minutes. A new code replaces older ones.</Trans>
              }
              submitLabel={t`Confirm`}
              pendingLabel={t`Checking…`}
              autoFocus
              onSubmit={(code) =>
                verify(() =>
                  unwrap(api.POST("/api/client/auth/mfa/email/verify", { body: { code } })),
                )
              }
            />
          )}
        </div>
      )}
      {method === "recovery" && (
        <CodeForm
          fullWidth
          key="recovery"
          kind="recovery"
          label={t`Recovery code`}
          hint={
            <Trans>
              Each recovery code works once. After using one, set up your second factor again or
              create new codes.
            </Trans>
          }
          submitLabel={t`Confirm`}
          pendingLabel={t`Checking…`}
          onSubmit={(code) =>
            verify(() => unwrap(api.POST("/api/client/auth/mfa/recovery", { body: { code } })))
          }
        />
      )}
      <PendingExpiry expiresAt={pendingExpiresAt} />
      <CancelSignIn />
    </div>
  );
}
