import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { buttonVariants } from "@/components/ui/button";
import { AuthCardPage, authLinkClass } from "@/features/auth/auth-card-page";
import { AuthOutcome } from "@/features/auth/auth-outcome";
import { SetPasswordForm } from "@/features/auth/set-password-form";
import { useUrlToken } from "@/features/auth/url-token";
import { api, unwrap } from "@/lib/api";

type Step = "form" | "done" | "invalid";

/**
 * `/password-reset/confirm#token=…` (SPEC-0008 D16): the link of the reset
 * mail. Choosing the password consumes the token and ends every session of
 * the account, also one in this browser.
 */
export function PasswordResetConfirmPage() {
  const { t } = useLingui();
  const queryClient = useQueryClient();
  const token = useUrlToken();
  const [step, setStep] = useState<Step>(token === undefined ? "invalid" : "form");
  const [initial] = useState(step);

  return (
    <AuthCardPage
      title={t`Choose a new password`}
      description={
        step === "form" ? (
          <Trans>The new password replaces the old one, also for SFTP.</Trans>
        ) : undefined
      }
    >
      {step === "form" && token !== undefined && (
        <SetPasswordForm
          submit={async (password) => {
            await unwrap(
              api.POST("/api/client/auth/password-reset/confirm", { body: { token, password } }),
            );
          }}
          submitLabel={t`Save new password`}
          pendingLabel={t`Saving…`}
          failureFallback={t`The password could not be saved. Check your connection and try again.`}
          onTokenInvalid={() => setStep("invalid")}
          onDone={() => {
            // Every session of the account was ended (S-03); nothing of it may stay cached.
            queryClient.clear();
            setStep("done");
          }}
        />
      )}
      {step === "done" && (
        <div className="flex flex-col gap-5">
          <AuthOutcome tone="success" title={t`Your password was reset`}>
            <p>
              <Trans>
                All sessions of the account were signed out, and open SFTP connections, file
                transfers and consoles were ended. Sign in with the new password.
              </Trans>
            </p>
          </AuthOutcome>
          <Link to="/login" className={buttonVariants({ className: "w-full" })}>
            <Trans>Sign in</Trans>
          </Link>
        </div>
      )}
      {step === "invalid" && (
        <div className="flex flex-col gap-5">
          <AuthOutcome
            tone="problem"
            title={t`This reset link does not work`}
            focus={initial !== "invalid"}
          >
            <p>
              <Trans>
                The link is incomplete, was already used, or has expired. A reset link works once
                and for 60 minutes, and a newer link replaces older ones.
              </Trans>
            </p>
          </AuthOutcome>
          <Link to="/password-reset" className={buttonVariants({ className: "w-full" })}>
            <Trans>Request a new link</Trans>
          </Link>
          <Link to="/login" className={authLinkClass}>
            <Trans>Back to sign-in</Trans>
          </Link>
        </div>
      )}
    </AuthCardPage>
  );
}
