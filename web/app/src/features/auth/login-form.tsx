import { Trans, useLingui } from "@lingui/react/macro";
import { CircleAlertIcon } from "lucide-react";
import { type FormEvent, useId, useRef, useState } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { type LoginStep, stepOf } from "@/features/auth/auth-state";
import { CaptchaCheck, useCaptcha } from "@/features/auth/captcha/captcha";
import { checkboxClass } from "@/features/eggs/form-fields";
import { ApiError, api, unwrap } from "@/lib/api";
import { formatWait } from "@/lib/format";
import { problemMessage } from "@/lib/problem-messages";

interface FieldErrors {
  identifier?: string;
  password?: string;
}

type LoginFailure =
  | { kind: "invalid_credentials" }
  | { kind: "rate_limited"; retryAfterSeconds: number | undefined }
  | { kind: "problem"; code: string }
  | { kind: "captcha_pending" }
  | { kind: "captcha_blocked" }
  | { kind: "other" };

/**
 * Password login (SPEC-0001 § Behavior 2, SPEC-0009 D1, D10). The password
 * lives only in the form element and the single request; it is never put into
 * React Query state. The result says where the sign-in continues: the app, the
 * second step (`mfa_pending`) or the first-factor setup (`mfa_setup_required`).
 * With `auth.captcha` on, the form carries the captcha of purpose `login`
 * (D15, D48); a solution is single use, so every attempt gets a fresh one.
 */
export function LoginForm({
  onSignedIn,
}: {
  onSignedIn: (step: LoginStep) => void | Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const identifierRef = useRef<HTMLInputElement>(null);
  const passwordRef = useRef<HTMLInputElement>(null);
  const [errors, setErrors] = useState<FieldErrors>({});
  const [failure, setFailure] = useState<LoginFailure | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const captcha = useCaptcha("login");

  function validate(identifier: string, password: string): FieldErrors {
    const next: FieldErrors = {};
    if (identifier.trim() === "") next.identifier = t`Enter your username or email address.`;
    if (password === "") next.password = t`Enter your password.`;
    return next;
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const data = new FormData(event.currentTarget);
    const identifier = String(data.get("identifier") ?? "");
    const password = String(data.get("password") ?? "");
    const remember = data.get("remember") === "on";
    const next = validate(identifier, password);
    setErrors(next);
    setFailure(undefined);
    if (next.identifier !== undefined) {
      identifierRef.current?.focus();
      return;
    }
    if (next.password !== undefined) {
      passwordRef.current?.focus();
      return;
    }

    setPending(true);
    let sent = false;
    try {
      const check = await captcha.take();
      if (check.kind === "pending" || check.kind === "blocked") {
        // D94: a required captcha that could not be solved sends nothing.
        setFailure({ kind: check.kind === "pending" ? "captcha_pending" : "captcha_blocked" });
        captcha.focus();
        return;
      }
      sent = true;
      const result = await unwrap(
        api.POST("/api/client/auth/login", {
          body: {
            identifier,
            password,
            ...(remember ? { remember: true } : {}),
            ...(check.kind === "solution" ? { captcha: check.solution } : {}),
          },
        }),
      );
      await onSignedIn(stepOf(result));
    } catch (error) {
      // The solution is spent (D48 single use); the next attempt needs a new one.
      if (sent) captcha.renew();
      if (error instanceof ApiError && error.code === "invalid_credentials") {
        setFailure({ kind: "invalid_credentials" });
        passwordRef.current?.select();
      } else if (error instanceof ApiError && error.code === "rate_limited") {
        setFailure({ kind: "rate_limited", retryAfterSeconds: error.retryAfterSeconds });
      } else if (
        error instanceof ApiError &&
        (error.code === "account_suspended" || error.code === "captcha_failed")
      ) {
        setFailure({ kind: "problem", code: error.code });
      } else {
        setFailure({ kind: "other" });
      }
    } finally {
      setPending(false);
    }
  }

  function failureText(value: LoginFailure): string {
    switch (value.kind) {
      case "invalid_credentials":
        return t`The username, email address or password is not correct.`;
      case "rate_limited": {
        if (value.retryAfterSeconds === undefined) {
          return t`Too many sign-in attempts. Try again later.`;
        }
        const wait = formatWait(value.retryAfterSeconds, i18n.locale);
        return t`Too many sign-in attempts. Try again in ${wait}.`;
      }
      case "problem":
        return problemMessage(i18n, value.code);
      case "captcha_pending":
        return t`Complete the security check first.`;
      case "captcha_blocked":
        return t`Not signed in: the security check did not work. Try it again below.`;
      case "other":
        return t`Sign-in failed. Check your connection and try again.`;
    }
  }

  const identifierErrorId = `${id}-identifier-error`;
  const passwordErrorId = `${id}-password-error`;

  return (
    <form noValidate onSubmit={(event) => void handleSubmit(event)} className="flex flex-col gap-5">
      {failure !== undefined && (
        <Alert variant="destructive" data-failure={failure.kind}>
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>{failureText(failure)}</AlertDescription>
        </Alert>
      )}
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${id}-identifier`}>
          <Trans>Username or email address</Trans>
        </Label>
        <Input
          ref={identifierRef}
          id={`${id}-identifier`}
          name="identifier"
          type="text"
          required
          autoComplete="username"
          autoCapitalize="none"
          spellCheck={false}
          className="h-10"
          aria-invalid={errors.identifier !== undefined}
          aria-describedby={errors.identifier !== undefined ? identifierErrorId : undefined}
        />
        {errors.identifier !== undefined && (
          <p id={identifierErrorId} className="text-sm text-destructive">
            {errors.identifier}
          </p>
        )}
      </div>
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${id}-password`}>
          <Trans>Password</Trans>
        </Label>
        <Input
          ref={passwordRef}
          id={`${id}-password`}
          name="password"
          type="password"
          required
          autoComplete="current-password"
          className="h-10"
          aria-invalid={errors.password !== undefined}
          aria-describedby={errors.password !== undefined ? passwordErrorId : undefined}
        />
        {errors.password !== undefined && (
          <p id={passwordErrorId} className="text-sm text-destructive">
            {errors.password}
          </p>
        )}
      </div>
      <Label htmlFor={`${id}-remember`} className="w-fit cursor-pointer leading-snug font-normal">
        <input id={`${id}-remember`} name="remember" type="checkbox" className={checkboxClass} />
        <Trans>Stay signed in on this device for up to 30 days</Trans>
      </Label>
      <CaptchaCheck captcha={captcha} />
      <Button type="submit" className="w-full" aria-disabled={pending} aria-busy={pending}>
        {pending ? <Trans>Signing in…</Trans> : <Trans>Sign in</Trans>}
      </Button>
    </form>
  );
}
