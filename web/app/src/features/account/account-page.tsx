import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { CircleAlertIcon, CircleCheckIcon } from "lucide-react";
import { type FormEvent, type RefObject, useId, useRef, useState } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { SettingsAnchor } from "@/components/layout/settings-layout";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { AccountIdentityHeader } from "@/features/account/account-identity";
import { AccountNav } from "@/features/account/account-nav";
import { accountQueryKey, accountQueryOptions } from "@/features/account/account-queries";
import { AccountColumns } from "@/features/account/account-ui";
import { DeleteAccountSection } from "@/features/account/delete-account-section";
import { ExportAccountSection } from "@/features/account/export-account-section";
import { ProfileSection } from "@/features/account/profile-section";
import { SudoCancelled, useSudo } from "@/features/auth/sudo";
import { ApiError, api, unwrap } from "@/lib/api";
import { formatWait } from "@/lib/format";
import { problemMessage } from "@/lib/problem-messages";

/** SPEC-0001 password rules, checked here only to help; the panel decides. */
export const PASSWORD_MIN_CODE_POINTS = 15;
export const PASSWORD_MAX_CODE_POINTS = 256;

interface FieldErrors {
  current?: string;
  next?: string;
  confirm?: string;
}

/**
 * `/account` (§ 7.9; SPEC-0009 P-AUTH-09): the profile (username, email
 * change), the password change (the M3 revocation trigger, § 6.1), the
 * account data export (TASK-0148 FT-P1) and the account deletion (D26).
 */
export function AccountPage() {
  const { t } = useLingui();
  return (
    <>
      <PageHeader title={t`Account`} tabs={<AccountNav />} />
      <AccountIdentityHeader />
      <AccountColumns
        first={
          <>
            <SettingsAnchor id="account-profile">
              <ProfileSection />
            </SettingsAnchor>
            <SettingsAnchor id="account-export">
              <ExportAccountSection />
            </SettingsAnchor>
          </>
        }
        second={
          <>
            <SettingsAnchor id="account-password">
              <Card className="min-w-0">
                <CardHeader>
                  <CardTitle>
                    <h2 className="text-section">
                      <Trans>Change password</Trans>
                    </h2>
                  </CardTitle>
                </CardHeader>
                <CardContent>
                  <PasswordForm />
                </CardContent>
              </Card>
            </SettingsAnchor>
            <SettingsAnchor id="account-delete">
              <DeleteAccountSection />
            </SettingsAnchor>
          </>
        }
      />
    </>
  );
}

/**
 * The passwords live only in the form elements and the single request; they
 * never enter React Query, React state or storage (S-13). The change needs
 * sudo (SPEC-0009 D9); an account without a password (IdP-only) sets its first
 * one with the sudo confirmation alone (D88).
 */
function PasswordForm() {
  const { t, i18n } = useLingui();
  const id = useId();
  const sudo = useSudo();
  const queryClient = useQueryClient();
  const account = useQuery(accountQueryOptions);
  const hasPassword = account.data?.has_password !== false;
  const formRef = useRef<HTMLFormElement>(null);
  const currentRef = useRef<HTMLInputElement>(null);
  const nextRef = useRef<HTMLInputElement>(null);
  const confirmRef = useRef<HTMLInputElement>(null);
  const [errors, setErrors] = useState<FieldErrors>({});
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [done, setDone] = useState(false);
  const [pending, setPending] = useState(false);

  function validate(current: string, next: string, confirm: string): FieldErrors {
    const result: FieldErrors = {};
    const length = [...next].length;
    if (hasPassword && current === "") result.current = t`Enter your current password.`;
    if (length < PASSWORD_MIN_CODE_POINTS || length > PASSWORD_MAX_CODE_POINTS) {
      result.next = t`Use ${PASSWORD_MIN_CODE_POINTS} to ${PASSWORD_MAX_CODE_POINTS} characters.`;
    } else if (hasPassword && next === current) {
      result.next = t`The new password must be different from the current one.`;
    }
    if (confirm !== next) result.confirm = t`The passwords do not match.`;
    return result;
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const data = new FormData(event.currentTarget);
    const current = String(data.get("current_password") ?? "");
    const next = String(data.get("new_password") ?? "");
    const confirm = String(data.get("confirm_password") ?? "");
    const found = validate(current, next, confirm);
    setErrors(found);
    setFailure(undefined);
    setDone(false);
    if (found.current !== undefined) return currentRef.current?.focus();
    if (found.next !== undefined) return nextRef.current?.focus();
    if (found.confirm !== undefined) return confirmRef.current?.focus();

    setPending(true);
    try {
      await sudo.run(() =>
        unwrap(
          api.POST("/api/client/account/password", {
            body: hasPassword
              ? { current_password: current, new_password: next }
              : { new_password: next },
          }),
        ),
      );
      formRef.current?.reset();
      // A first password (D88) turns has_password on: the form and the sudo
      // dialog must ask for it from now on.
      if (!hasPassword) await queryClient.invalidateQueries({ queryKey: accountQueryKey });
      setDone(true);
    } catch (error) {
      if (error instanceof SudoCancelled) {
        // The user closed the confirmation; the change was not applied.
      } else if (error instanceof ApiError && error.code === "invalid_credentials") {
        setErrors({ current: t`The current password is not correct.` });
        currentRef.current?.select();
      } else if (error instanceof ApiError && error.code === "validation_failed") {
        setErrors({ next: t`The panel does not accept this password. Choose another one.` });
        nextRef.current?.focus();
      } else if (error instanceof ApiError && error.code === "rate_limited") {
        setFailure(
          error.retryAfterSeconds !== undefined
            ? t`Too many attempts. Try again in ${formatWait(error.retryAfterSeconds, i18n.locale)}.`
            : t`Too many attempts. Try again later.`,
        );
      } else if (error instanceof ApiError && error.code !== undefined) {
        setFailure(problemMessage(i18n, error.code));
      } else {
        setFailure(t`The password could not be changed. Check your connection and try again.`);
      }
    } finally {
      setPending(false);
    }
  }

  const field = (
    name: "current_password" | "new_password" | "confirm_password",
    key: keyof FieldErrors,
    label: string,
    ref: RefObject<HTMLInputElement | null>,
    autoComplete: string,
    hint?: string,
  ) => {
    const error = errors[key];
    const describedBy = [
      hint !== undefined ? `${id}-${key}-hint` : "",
      error !== undefined ? `${id}-${key}-error` : "",
    ]
      .filter(Boolean)
      .join(" ");
    return (
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${id}-${key}`}>{label}</Label>
        <Input
          ref={ref}
          id={`${id}-${key}`}
          name={name}
          type="password"
          autoComplete={autoComplete}
          className="h-10 max-w-sm"
          aria-invalid={error !== undefined}
          aria-describedby={describedBy === "" ? undefined : describedBy}
        />
        {hint !== undefined && (
          <p id={`${id}-${key}-hint`} className="text-sm text-muted-foreground">
            {hint}
          </p>
        )}
        {error !== undefined && (
          <p id={`${id}-${key}-error`} className="text-sm text-destructive">
            {error}
          </p>
        )}
      </div>
    );
  };

  return (
    <form
      ref={formRef}
      noValidate
      onSubmit={(event) => void handleSubmit(event)}
      className="flex flex-col gap-5"
    >
      {done && (
        <Alert>
          <CircleCheckIcon aria-hidden="true" />
          <AlertTitle>
            <Trans>Your password was changed</Trans>
          </AlertTitle>
          <AlertDescription>
            <Trans>
              All your other sessions were signed out, and open SFTP connections, file transfers and
              consoles were ended. Use the new password from now on, also for SFTP.
            </Trans>
          </AlertDescription>
        </Alert>
      )}
      {failure !== undefined && (
        <Alert variant="destructive">
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>{failure}</AlertDescription>
        </Alert>
      )}
      {hasPassword &&
        field("current_password", "current", t`Current password`, currentRef, "current-password")}
      {field(
        "new_password",
        "next",
        t`New password`,
        nextRef,
        "new-password",
        t`At least ${PASSWORD_MIN_CODE_POINTS} characters. A passphrase of several words works well.`,
      )}
      {field("confirm_password", "confirm", t`Repeat the new password`, confirmRef, "new-password")}
      <Button
        type="submit"
        variant="outline"
        className="self-start"
        aria-busy={pending}
        aria-disabled={pending}
      >
        {pending ? <Trans>Changing the password…</Trans> : <Trans>Change password</Trans>}
      </Button>
    </form>
  );
}
