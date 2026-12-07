import { Trans, useLingui } from "@lingui/react/macro";
import { Link } from "@tanstack/react-router";
import { AuthCardPage, authLinkClass } from "@/features/auth/auth-card-page";
import { EmailLinkRequest } from "@/features/auth/email-link-request";
import { api, unwrap } from "@/lib/api";

/**
 * `/password-reset` (SPEC-0008 D16, P-AUTH-02): asks for the account's email
 * address. The panel answers the same 202 for known, unknown and setup-pending
 * addresses, so the page shows the same confirmation for all of them.
 */
export function PasswordResetRequestPage() {
  const { t } = useLingui();
  return (
    <AuthCardPage
      title={t`Reset your password`}
      description={
        <Trans>
          Enter the email address of your panel account. The panel then sends you a link to choose a
          new password.
        </Trans>
      }
    >
      <EmailLinkRequest
        captchaPurpose="reset"
        send={async (email, captcha) => {
          await unwrap(
            api.POST("/api/client/auth/password-reset", {
              body: { email, ...(captcha !== undefined ? { captcha } : {}) },
            }),
          );
        }}
        submitLabel={t`Send reset link`}
        pendingLabel={t`Sending…`}
        sentTitle={t`Check your inbox`}
        sentDescription={
          <div className="flex flex-col gap-2">
            <p>
              <Trans>
                If an account uses this address, it gets an email with a link to reset the password.
                The link works once and for 60 minutes. Look in the spam folder too.
              </Trans>
            </p>
            <p>
              <Trans>
                An account that was never set up gets no reset link.{" "}
                <Link to="/account-setup" className="underline underline-offset-3">
                  Request a new setup link
                </Link>{" "}
                instead.
              </Trans>
            </p>
          </div>
        }
        failureFallback={t`The link could not be requested. Check your connection and try again.`}
        extra={
          <Link to="/login" className={authLinkClass}>
            <Trans>Back to sign-in</Trans>
          </Link>
        }
      />
    </AuthCardPage>
  );
}
