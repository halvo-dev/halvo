import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { buttonVariants } from "@/components/ui/button";
import { AuthCardPage, authLinkClass } from "@/features/auth/auth-card-page";
import { AuthOutcome } from "@/features/auth/auth-outcome";
import { EmailLinkRequest } from "@/features/auth/email-link-request";
import { SetPasswordForm } from "@/features/auth/set-password-form";
import { useUrlToken } from "@/features/auth/url-token";
import { api, unwrap } from "@/lib/api";

type Step = "form" | "done" | "invalid" | "request";

/**
 * `/account-setup#token=…` (SPEC-0008 D15, P-AUTH-02): an account created
 * without a password (for example by being added as a subuser) chooses its
 * password from the setup mail. Without a working link the page asks for a
 * new one (D47 resend), with the same answer for every address.
 */
export function AccountSetupPage() {
  const { t } = useLingui();
  const queryClient = useQueryClient();
  const token = useUrlToken();
  const [step, setStep] = useState<Step>(token === undefined ? "request" : "form");

  const title =
    step === "request" || step === "invalid" ? t`Request a new setup link` : t`Set up your account`;
  return (
    <AuthCardPage
      title={title}
      description={
        step === "form" ? (
          <Trans>
            Choose the password for your panel account. You use it to sign in to the panel and to
            SFTP.
          </Trans>
        ) : step === "request" ? (
          <Trans>
            Enter the email address the account was created for. The panel sends a new link to set
            it up; older links stop working.
          </Trans>
        ) : undefined
      }
    >
      {step === "form" && token !== undefined && (
        <SetPasswordForm
          submit={async (password) => {
            await unwrap(api.POST("/api/client/auth/account-setup", { body: { token, password } }));
          }}
          submitLabel={t`Set up account`}
          pendingLabel={t`Setting up…`}
          failureFallback={t`The account could not be set up. Check your connection and try again.`}
          onTokenInvalid={() => setStep("invalid")}
          onDone={() => {
            queryClient.clear();
            setStep("done");
          }}
        />
      )}
      {step === "done" && (
        <div className="flex flex-col gap-5">
          <AuthOutcome tone="success" title={t`Your account is set up`}>
            <p>
              <Trans>Sign in with your username or email address and the new password.</Trans>
            </p>
          </AuthOutcome>
          <Link to="/login" className={buttonVariants({ className: "w-full" })}>
            <Trans>Sign in</Trans>
          </Link>
        </div>
      )}
      {(step === "invalid" || step === "request") && (
        <div className="flex flex-col gap-5">
          {step === "invalid" && (
            <AuthOutcome tone="problem" title={t`This setup link does not work`}>
              <p>
                <Trans>
                  The link was already used, has expired, or was replaced by a newer one. A setup
                  link works once and for 7 days. Request a new one below.
                </Trans>
              </p>
            </AuthOutcome>
          )}
          <SetupResend />
        </div>
      )}
    </AuthCardPage>
  );
}

function SetupResend() {
  const { t } = useLingui();
  return (
    <EmailLinkRequest
      captchaPurpose="setup"
      send={async (email, captcha) => {
        await unwrap(
          api.POST("/api/client/auth/account-setup/resend", {
            body: { email, ...(captcha !== undefined ? { captcha } : {}) },
          }),
        );
      }}
      submitLabel={t`Send setup link`}
      pendingLabel={t`Sending…`}
      sentTitle={t`Check your inbox`}
      sentDescription={
        <p>
          <Trans>
            If an account with this address still waits to be set up, it gets an email with a new
            link. The link works once and for 7 days. Look in the spam folder too.
          </Trans>
        </p>
      }
      failureFallback={t`The link could not be requested. Check your connection and try again.`}
      extra={
        <div className="flex flex-col gap-1">
          <Link to="/password-reset" className={authLinkClass}>
            <Trans>Account already set up? Reset the password</Trans>
          </Link>
          <Link to="/login" className={authLinkClass}>
            <Trans>Back to sign-in</Trans>
          </Link>
        </div>
      }
    />
  );
}
