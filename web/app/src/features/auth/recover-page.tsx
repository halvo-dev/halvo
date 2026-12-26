// `/recover#token=<ticket>` (SPEC-0009 D45, D80; AC-15): the link printed by
// `halvo auth recover`. The ticket is read only from the fragment with
// `useUrlToken()` (a `?token=` is refused) and lives only in this component's
// memory and the one request. Redeeming sets a new password and signs in; under
// MFA enforcement the sign-in continues with the first-factor setup.
import { Trans, useLingui } from "@lingui/react/macro";
import { Link } from "@tanstack/react-router";
import { useRef, useState } from "react";
import { buttonVariants } from "@/components/ui/button";
import { AuthCardPage, authLinkClass } from "@/features/auth/auth-card-page";
import { AuthOutcome } from "@/features/auth/auth-outcome";
import { type LoginStep, stepOf } from "@/features/auth/auth-state";
import { useContinueSignIn } from "@/features/auth/login-page";
import { SetPasswordForm } from "@/features/auth/set-password-form";
import { useUrlToken } from "@/features/auth/url-token";
import { api, unwrap } from "@/lib/api";

export function RecoverPage() {
  const { t } = useLingui();
  const ticket = useUrlToken();
  const [invalid, setInvalid] = useState(ticket === undefined);
  const [initiallyInvalid] = useState(invalid);
  const step = useRef<LoginStep>("done");
  const continueSignIn = useContinueSignIn(undefined);

  return (
    <AuthCardPage
      title={t`Recover your account`}
      description={
        invalid ? undefined : (
          <Trans>
            Your second factors were removed. Choose a new password to sign in again; afterwards set
            up a second factor.
          </Trans>
        )
      }
    >
      {!invalid && ticket !== undefined && (
        <SetPasswordForm
          tokenField="/ticket"
          tokenInvalidCode="recovery_ticket_invalid"
          submit={async (password) => {
            const result = await unwrap(
              api.POST("/api/client/auth/recover", { body: { ticket, new_password: password } }),
            );
            step.current = stepOf(result);
          }}
          submitLabel={t`Save password and sign in`}
          pendingLabel={t`Saving…`}
          failureFallback={t`The password could not be saved. Check your connection and try again.`}
          onTokenInvalid={() => setInvalid(true)}
          onDone={() => void continueSignIn(step.current)}
        />
      )}
      {invalid && (
        <div className="flex flex-col gap-5">
          <AuthOutcome
            tone="problem"
            title={t`This recovery link does not work`}
            focus={!initiallyInvalid}
          >
            <p>
              <Trans>
                The link is incomplete, was already used, or has expired. A recovery link works once
                and for 15 minutes. An administrator of the server can create a new one with the
                command{" "}
                <code translate="no" className="font-mono text-[0.8125rem] text-foreground">
                  halvo auth recover
                </code>
                .
              </Trans>
            </p>
          </AuthOutcome>
          <Link to="/login" className={buttonVariants({ className: "w-full" })}>
            <Trans>Back to sign-in</Trans>
          </Link>
          <Link to="/password-reset" className={authLinkClass}>
            <Trans>Forgot your password?</Trans>
          </Link>
        </div>
      )}
    </AuthCardPage>
  );
}
