import { useLingui } from "@lingui/react/macro";
import { CircleAlertIcon } from "lucide-react";
import { type FormEvent, useRef, useState } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import {
  type NewPasswordErrors,
  NewPasswordFields,
  useValidateNewPassword,
} from "@/features/auth/new-password-fields";
import { ApiError } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatWait } from "@/lib/format";

/**
 * Chooses the password of a reset or setup link. `submit` sends the one
 * request with the link token; the password is read from the form once and
 * never kept in state, the query cache or storage (S-13). A `token_invalid`
 * (used, expired, replaced by a newer link) is handed to `onTokenInvalid`.
 */
export function SetPasswordForm({
  submit,
  submitLabel,
  pendingLabel,
  failureFallback,
  onTokenInvalid,
  onDone,
  tokenField = "/token",
  tokenInvalidCode = "token_invalid",
}: {
  submit: (password: string) => Promise<void>;
  submitLabel: string;
  pendingLabel: string;
  failureFallback: string;
  onTokenInvalid: () => void;
  onDone: () => void;
  /** The JSON Pointer of the link token in the request (`/ticket` for the recovery link). */
  tokenField?: string;
  /** The code of a used or expired link (`recovery_ticket_invalid` for the recovery link). */
  tokenInvalidCode?: "token_invalid" | "recovery_ticket_invalid";
}) {
  const { t, i18n } = useLingui();
  const validate = useValidateNewPassword();
  const passwordRef = useRef<HTMLInputElement>(null);
  const confirmRef = useRef<HTMLInputElement>(null);
  const [errors, setErrors] = useState<NewPasswordErrors>({});
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const data = new FormData(event.currentTarget);
    const password = String(data.get("password") ?? "");
    const confirm = String(data.get("confirm") ?? "");
    const found = validate(password, confirm);
    setErrors(found);
    setFailure(undefined);
    if (found.password !== undefined) return passwordRef.current?.focus();
    if (found.confirm !== undefined) return confirmRef.current?.focus();

    setPending(true);
    try {
      await submit(password);
      onDone();
    } catch (error) {
      if (error instanceof ApiError && error.code === tokenInvalidCode) {
        onTokenInvalid();
      } else if (error instanceof ApiError && error.code === "validation_failed") {
        if (error.fieldErrors.some((field) => field.pointer === tokenField)) {
          onTokenInvalid();
          return;
        }
        setErrors({ password: t`The panel does not accept this password. Choose another one.` });
        passwordRef.current?.focus();
      } else if (error instanceof ApiError && error.code === "rate_limited") {
        setFailure(
          error.retryAfterSeconds !== undefined
            ? t`Too many attempts. Try again in ${formatWait(error.retryAfterSeconds, i18n.locale)}.`
            : t`Too many attempts. Try again later.`,
        );
      } else {
        setFailure(failureText(i18n, error, failureFallback));
      }
    } finally {
      setPending(false);
    }
  }

  return (
    <form noValidate onSubmit={(event) => void handleSubmit(event)} className="flex flex-col gap-5">
      {failure !== undefined && (
        <Alert variant="destructive">
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>{failure}</AlertDescription>
        </Alert>
      )}
      <NewPasswordFields errors={errors} passwordRef={passwordRef} confirmRef={confirmRef} />
      <Button type="submit" className="w-full" aria-disabled={pending} aria-busy={pending}>
        {pending ? pendingLabel : submitLabel}
      </Button>
    </form>
  );
}
