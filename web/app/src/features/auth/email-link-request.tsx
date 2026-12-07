import { Trans, useLingui } from "@lingui/react/macro";
import { CircleAlertIcon, MailCheckIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { CaptchaCheck, useCaptcha } from "@/features/auth/captcha/captcha";
import type { CaptchaPurpose, CaptchaSolution } from "@/features/auth/captcha/captcha-session";
import { ApiError } from "@/lib/api";
import { headingFocusClass } from "@/lib/focus";
import { failureText } from "@/lib/form-errors";
import { formatWait } from "@/lib/format";
import { cn } from "@/lib/utils";

/** `PasswordResetRequest.email` and `AccountSetupResendRequest.email` (D47). */
export const EMAIL_MAX_LENGTH = 254;
const EMAIL_SHAPE = /^[^\s@]+@[^\s@]+$/u;

/**
 * Asks for an email address and sends one request for a mail link (password
 * reset, account setup resend). The panel answers the same empty 202 for every
 * address (D16, D47), so the page always shows the same confirmation and never
 * says whether an account exists; only a rate limit or a failed request is
 * shown as an error. With `auth.captcha` on, every request carries a fresh
 * captcha of `captchaPurpose` (SPEC-0009 D15, D48).
 */
export function EmailLinkRequest({
  send,
  captchaPurpose,
  submitLabel,
  pendingLabel,
  sentTitle,
  sentDescription,
  failureFallback,
  extra,
}: {
  send: (email: string, captcha: CaptchaSolution | undefined) => Promise<void>;
  captchaPurpose: CaptchaPurpose;
  submitLabel: string;
  pendingLabel: string;
  sentTitle: string;
  sentDescription: ReactNode;
  failureFallback: string;
  /** Shown below the form and the confirmation (links to the other flows). */
  extra?: ReactNode;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const emailRef = useRef<HTMLInputElement>(null);
  const sentRef = useRef<HTMLHeadingElement>(null);
  const [fieldError, setFieldError] = useState<string | undefined>(undefined);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const [sent, setSent] = useState(false);
  const [focusForm, setFocusForm] = useState(false);
  const captcha = useCaptcha(captchaPurpose);

  useEffect(() => {
    if (sent) sentRef.current?.focus();
  }, [sent]);
  useEffect(() => {
    if (!focusForm) return;
    emailRef.current?.focus();
    setFocusForm(false);
  }, [focusForm]);

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const email = String(new FormData(event.currentTarget).get("email") ?? "").trim();
    setFailure(undefined);
    if (!EMAIL_SHAPE.test(email) || email.length > EMAIL_MAX_LENGTH) {
      setFieldError(t`Enter the email address of your account.`);
      emailRef.current?.focus();
      return;
    }
    setFieldError(undefined);
    setPending(true);
    let sentRequest = false;
    try {
      const check = await captcha.take();
      if (check.kind === "pending" || check.kind === "blocked") {
        // D94: a required captcha that could not be solved sends nothing.
        setFailure(
          check.kind === "pending"
            ? t`Complete the security check first.`
            : t`Nothing was sent: the security check did not work. Try it again below.`,
        );
        captcha.focus();
        return;
      }
      sentRequest = true;
      await send(email, check.kind === "solution" ? check.solution : undefined);
      setSent(true);
    } catch (error) {
      // The solution is spent (D48 single use); the next attempt needs a new one.
      if (sentRequest) captcha.renew();
      if (error instanceof ApiError && error.code === "validation_failed") {
        setFieldError(t`Enter the email address of your account.`);
        emailRef.current?.focus();
      } else if (error instanceof ApiError && error.code === "rate_limited") {
        setFailure(
          error.retryAfterSeconds !== undefined
            ? t`Too many requests for links. Try again in ${formatWait(error.retryAfterSeconds, i18n.locale)}.`
            : t`Too many requests for links. Try again later.`,
        );
      } else {
        setFailure(failureText(i18n, error, failureFallback));
      }
    } finally {
      setPending(false);
    }
  }

  if (sent) {
    return (
      <div className="flex flex-col gap-5">
        <div role="status" className="flex flex-col gap-2" data-state="sent">
          <h2
            ref={sentRef}
            tabIndex={-1}
            className={cn("flex items-start gap-2 font-medium", headingFocusClass)}
          >
            <MailCheckIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
            <span className="min-w-0 break-words">{sentTitle}</span>
          </h2>
          <div className="text-sm text-muted-foreground">{sentDescription}</div>
        </div>
        <Button
          variant="outline"
          className="self-start"
          onClick={() => {
            // The last solution was spent on the sent request.
            captcha.renew();
            setSent(false);
            setFocusForm(true);
          }}
        >
          <Trans>Use a different address</Trans>
        </Button>
        {extra}
      </div>
    );
  }

  const errorId = `${id}-email-error`;
  return (
    <div className="flex flex-col gap-5">
      <form
        noValidate
        onSubmit={(event) => void handleSubmit(event)}
        className="flex flex-col gap-5"
      >
        {failure !== undefined && (
          <Alert variant="destructive">
            <CircleAlertIcon aria-hidden="true" />
            <AlertDescription>{failure}</AlertDescription>
          </Alert>
        )}
        <div className="flex flex-col gap-2">
          <Label htmlFor={`${id}-email`}>
            <Trans>Email address</Trans>
          </Label>
          <Input
            ref={emailRef}
            id={`${id}-email`}
            name="email"
            type="email"
            inputMode="email"
            autoComplete="email"
            autoCapitalize="none"
            spellCheck={false}
            maxLength={EMAIL_MAX_LENGTH}
            className="h-10"
            aria-invalid={fieldError !== undefined}
            aria-describedby={fieldError !== undefined ? errorId : undefined}
          />
          {fieldError !== undefined && (
            <p id={errorId} className="text-sm text-destructive">
              {fieldError}
            </p>
          )}
        </div>
        <CaptchaCheck captcha={captcha} />
        <Button type="submit" className="w-full" aria-disabled={pending} aria-busy={pending}>
          {pending ? pendingLabel : submitLabel}
        </Button>
      </form>
      {extra}
    </div>
  );
}
