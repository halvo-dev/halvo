// `/account/email/confirm#token=<token>` (SPEC-0009 D46, D80): the link of
// the email change mail. The token is read only from the fragment with
// `useUrlToken()` (a `?token=` is refused) and removed from the address bar at
// once; it lives only in this component's memory and the one request (T-B07).
// The page works with or without a session and never needs sudo. Confirming
// sets the new address and signs out every session of the account, also one in
// this browser. Every refusal of the link shows the same text; only the IP
// limit of D80 (30 attempts per hour) has its own, with the wait.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CircleAlertIcon } from "lucide-react";
import { useState } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import { AuthCardPage, authLinkClass } from "@/features/auth/auth-card-page";
import { AuthOutcome } from "@/features/auth/auth-outcome";
import { useUrlToken } from "@/features/auth/url-token";
import { ApiError, api, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatWait } from "@/lib/format";

type Step = "ready" | "done" | "invalid";

/** Answers that mean "this link cannot be used", whatever the reason. */
const LINK_REFUSALS = new Set(["token_invalid", "validation_failed", "bad_request", "conflict"]);

export function EmailConfirmPage() {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const token = useUrlToken();
  const [step, setStep] = useState<Step>(token === undefined ? "invalid" : "ready");
  const [initial] = useState(step);
  const [pending, setPending] = useState(false);
  const [failure, setFailure] = useState<string | undefined>(undefined);

  async function confirm() {
    if (pending || token === undefined) return;
    setPending(true);
    setFailure(undefined);
    try {
      await unwrap(api.POST("/api/client/account/email/confirm", { body: { token } }));
      // Every session of the account was ended (D46); nothing of it may stay cached.
      queryClient.clear();
      setStep("done");
    } catch (error) {
      if (error instanceof ApiError && error.code !== undefined && LINK_REFUSALS.has(error.code)) {
        setStep("invalid");
      } else if (error instanceof ApiError && error.code === "rate_limited") {
        setFailure(
          error.retryAfterSeconds !== undefined
            ? t`Too many attempts from your network. Try again in ${formatWait(error.retryAfterSeconds, i18n.locale)}.`
            : t`Too many attempts from your network. Try again later.`,
        );
      } else {
        setFailure(
          failureText(
            i18n,
            error,
            t`The address could not be confirmed. Check your connection and try again.`,
          ),
        );
      }
    } finally {
      setPending(false);
    }
  }

  return (
    <AuthCardPage
      title={t`Confirm your new email address`}
      description={
        step === "ready" ? (
          <Trans>
            Your account will use the new address for signing in and for mail. Afterwards every
            session of your account is signed out, and you sign in again.
          </Trans>
        ) : undefined
      }
    >
      {step === "ready" && (
        <div className="flex flex-col gap-5">
          {failure !== undefined && (
            <Alert variant="destructive">
              <CircleAlertIcon aria-hidden="true" />
              <AlertDescription className="break-words">{failure}</AlertDescription>
            </Alert>
          )}
          <Button
            size="wrap"
            className="w-full"
            aria-busy={pending}
            aria-disabled={pending}
            onClick={() => void confirm()}
          >
            {pending ? <Trans>Confirming…</Trans> : <Trans>Confirm email address</Trans>}
          </Button>
        </div>
      )}
      {step === "done" && (
        <div className="flex flex-col gap-5">
          <AuthOutcome tone="success" title={t`Your email address was changed`}>
            <p>
              <Trans>
                Every session of your account was signed out. Sign in again with the new address.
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
            title={t`This confirmation link does not work`}
            focus={initial !== "invalid"}
          >
            <p>
              <Trans>
                The link is incomplete, was already used or has expired, or the address can no
                longer be used. A confirmation link works once and for 24 hours. Request the change
                again in your account.
              </Trans>
            </p>
          </AuthOutcome>
          <Link to="/account" className={buttonVariants({ className: "w-full" })}>
            <Trans>Go to your account</Trans>
          </Link>
          <Link to="/login" className={authLinkClass}>
            <Trans>Back to sign-in</Trans>
          </Link>
        </div>
      )}
    </AuthCardPage>
  );
}

/** `/account/deleted`: where the account deletion lands after signing out. */
export function AccountDeletedPage() {
  const { t } = useLingui();
  return (
    <AuthCardPage title={t`Account deleted`}>
      <div className="flex flex-col gap-5">
        <p className="text-sm break-words text-muted-foreground">
          <Trans>
            Your account and its sign-in data were removed, and you were signed out on every device.
          </Trans>
        </p>
        <Link to="/login" className={buttonVariants({ className: "w-full" })}>
          <Trans>Back to sign-in</Trans>
        </Link>
      </div>
    </AuthCardPage>
  );
}
