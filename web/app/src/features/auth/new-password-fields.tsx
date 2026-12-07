import { useLingui } from "@lingui/react/macro";
import { type RefObject, useId } from "react";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  PASSWORD_MAX_CODE_POINTS,
  PASSWORD_MIN_CODE_POINTS,
} from "@/features/account/account-page";

export interface NewPasswordErrors {
  password?: string;
  confirm?: string;
}

/** The SPEC-0001 rules, checked here only to help; the panel decides (01 §6). */
export function useValidateNewPassword(): (password: string, confirm: string) => NewPasswordErrors {
  const { t } = useLingui();
  return (password, confirm) => {
    const result: NewPasswordErrors = {};
    const length = [...password].length;
    if (length < PASSWORD_MIN_CODE_POINTS || length > PASSWORD_MAX_CODE_POINTS) {
      result.password = t`Use ${PASSWORD_MIN_CODE_POINTS} to ${PASSWORD_MAX_CODE_POINTS} characters.`;
    }
    if (confirm !== password) result.confirm = t`The passwords do not match.`;
    return result;
  };
}

/**
 * "New password" and "Repeat the new password" as uncontrolled inputs named
 * `password` and `confirm`: the values stay in the form elements and are read
 * once on submit (S-13).
 */
export function NewPasswordFields({
  errors,
  passwordRef,
  confirmRef,
}: {
  errors: NewPasswordErrors;
  passwordRef: RefObject<HTMLInputElement | null>;
  confirmRef: RefObject<HTMLInputElement | null>;
}) {
  const { t } = useLingui();
  const id = useId();
  const hintId = `${id}-password-hint`;
  const passwordErrorId = `${id}-password-error`;
  const confirmErrorId = `${id}-confirm-error`;
  return (
    <>
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${id}-password`}>{t`New password`}</Label>
        <Input
          ref={passwordRef}
          id={`${id}-password`}
          name="password"
          type="password"
          required
          autoComplete="new-password"
          className="h-10"
          aria-invalid={errors.password !== undefined}
          aria-describedby={errors.password !== undefined ? `${hintId} ${passwordErrorId}` : hintId}
        />
        <p id={hintId} className="text-sm text-muted-foreground">
          {t`At least ${PASSWORD_MIN_CODE_POINTS} characters. A passphrase of several words works well.`}
        </p>
        {errors.password !== undefined && (
          <p id={passwordErrorId} className="text-sm text-destructive">
            {errors.password}
          </p>
        )}
      </div>
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${id}-confirm`}>{t`Repeat the new password`}</Label>
        <Input
          ref={confirmRef}
          id={`${id}-confirm`}
          name="confirm"
          type="password"
          required
          autoComplete="new-password"
          className="h-10"
          aria-invalid={errors.confirm !== undefined}
          aria-describedby={errors.confirm !== undefined ? confirmErrorId : undefined}
        />
        {errors.confirm !== undefined && (
          <p id={confirmErrorId} className="text-sm text-destructive">
            {errors.confirm}
          </p>
        )}
      </div>
    </>
  );
}
