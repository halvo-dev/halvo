// Account deletion on `/account` (SPEC-0009 D26, D88; P-AUTH-09). The sudo
// confirmation comes first (D9, `sudo.ensure`), then a dialog that names what
// is lost, asks for the username as a deliberate confirmation and, when the
// account has a password, for the password again or a passkey assertion of a
// sudo challenge (D26, `AccountDelete`); the passkey also works while password
// login is off (D92). An account without a password (passkey- or IdP-only,
// `has_password: false`) is deleted on the sudo ticket alone (D88), whatever
// sudo method it used. The panel deletes every session; the page signs
// out in this browser too and shows `/account/deleted`.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { type FormEvent, useId, useRef, useState } from "react";
import {
  AlertDialog,
  AlertDialogClose,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { accountQueryOptions, mfaStatusQueryOptions } from "@/features/account/account-queries";
import { QueryFrame, SectionCard } from "@/features/account/account-ui";
import { stepFailureText } from "@/features/auth/auth-state";
import { SudoCancelled, useSudo } from "@/features/auth/sudo";
import {
  getPasskeyAssertion,
  PasskeyCeremonyError,
  passkeysSupported,
} from "@/features/auth/webauthn";
import { checkboxClass } from "@/features/eggs/form-fields";
import { type Account, ApiError, api, type Schemas, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";

export function DeleteAccountSection() {
  const { t } = useLingui();
  const account = useQuery(accountQueryOptions);
  return (
    <SectionCard
      title={t`Delete account`}
      description={<Trans>Deleting your account is permanent and cannot be undone.</Trans>}
    >
      <QueryFrame
        query={account}
        loadingLabel={t`Loading your account…`}
        errorTitle={t`Your account could not be loaded`}
      >
        {(data) => <DeleteAccount account={data} />}
      </QueryFrame>
    </SectionCard>
  );
}

interface FieldErrors {
  password?: string;
  confirmation?: string;
}

/** A passkey answer of the panel: unknown, blocked or an expired challenge. */
function isPasskeyRefusal(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    (error.code === "invalid_credentials" ||
      error.code === "passkey_suspect" ||
      error.code === "challenge_invalid")
  );
}

function DeleteAccount({ account }: { account: Account }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const sudo = useSudo();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const passwordRef = useRef<HTMLInputElement>(null);
  const confirmationRef = useRef<HTMLInputElement>(null);
  // Hidden while the sudo dialog asks again (the window ended meanwhile).
  const [hidden, setHidden] = useState(false);
  const [opening, setOpening] = useState(false);
  const [pending, setPending] = useState(false);
  const [errors, setErrors] = useState<FieldErrors>({});
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const hasPassword = account.has_password;
  const [open, setOpen] = useState(false);
  // Read only while the dialog is open (the sudo dialog usually cached it already).
  const mfa = useQuery({ ...mfaStatusQueryOptions, enabled: hasPassword && open });
  // D26: a user-verified passkey instead of the password, when the account has one.
  const passkeyOffered = hasPassword && (mfa.data?.passkeys ?? 0) > 0 && passkeysSupported();
  const [method, setMethod] = useState<"password" | "passkey">("password");
  const usePasskey = passkeyOffered && method === "passkey";

  async function start() {
    if (opening) return;
    setOpening(true);
    try {
      if (!(await sudo.ensure())) return;
      setErrors({});
      setFailure(undefined);
      setOpen(true);
    } finally {
      setOpening(false);
    }
  }

  function failureFor(error: unknown): string | undefined {
    if (error instanceof SudoCancelled) return undefined;
    if (error instanceof ApiError && error.code === "account_owns_servers") {
      return t`You still own servers. Delete them first, or ask an administrator to give them to another user.`;
    }
    if (error instanceof ApiError && error.code === "last_root_admin") {
      return t`You are the only root administrator. Make another user a root administrator first, so that the panel can still be managed.`;
    }
    return failureText(
      i18n,
      error,
      t`The account could not be deleted. Check your connection and try again.`,
    );
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const data = new FormData(event.currentTarget);
    // The password lives only in the input and the one request (S-13).
    const password = String(data.get("password") ?? "");
    const confirmation = String(data.get("confirmation") ?? "").trim();
    const found: FieldErrors = {};
    if (hasPassword && !usePasskey && password === "") found.password = t`Enter your password.`;
    if (confirmation !== account.username) {
      found.confirmation = t`Type your username exactly as shown to confirm.`;
    }
    setErrors(found);
    setFailure(undefined);
    if (found.password !== undefined) return passwordRef.current?.focus();
    if (found.confirmation !== undefined) return confirmationRef.current?.focus();

    setPending(true);
    try {
      const deleted = await sudo.retryInDialog(
        async () => {
          let body: Schemas["AccountDelete"] = {};
          if (usePasskey) {
            const options = await unwrap(api.POST("/api/client/auth/sudo/passkey/options"));
            const credential = await getPasskeyAssertion(options.public_key);
            body = { challenge_id: options.challenge_id, credential };
          } else if (hasPassword) {
            body = { password };
          }
          await unwrap(api.DELETE("/api/client/account", { body }));
          return true;
        },
        { setHidden, close: () => setOpen(false) },
      );
      if (deleted !== true) return;
      // Every session was deleted by the panel; end this one here as well
      // (a 401 only means it is already gone).
      try {
        await api.POST("/api/client/auth/logout");
      } catch {
        // Best effort: the session no longer exists on the panel.
      }
      // Leave the signed-in pages first: their mounted queries would refetch a cleared cache.
      await navigate({ to: "/account/deleted", replace: true });
      queryClient.clear();
    } catch (error) {
      if (usePasskey && (error instanceof PasskeyCeremonyError || isPasskeyRefusal(error))) {
        setFailure(stepFailureText(i18n, error));
      } else if (error instanceof ApiError && error.code === "invalid_credentials") {
        setErrors({ password: t`The password is not correct.` });
        passwordRef.current?.select();
      } else {
        setFailure(failureFor(error));
      }
    } finally {
      setPending(false);
    }
  }

  const fieldError = (key: keyof FieldErrors) =>
    errors[key] !== undefined ? (
      <p id={`${id}-${key}-error`} className="text-sm break-words text-destructive">
        {errors[key]}
      </p>
    ) : null;

  return (
    <div className="flex min-w-0 flex-col items-start gap-4">
      <ul className="flex list-disc flex-col gap-1 ps-5 text-sm break-words text-muted-foreground">
        <li>
          <Trans>You are signed out everywhere.</Trans>
        </li>
        <li>
          <Trans>Your API keys, SSH keys, passkeys and linked sign-in accounts are removed.</Trans>
        </li>
        <li>
          <Trans>You lose access to the servers that other users share with you.</Trans>
        </li>
        <li>
          <Trans>Servers you own must be deleted first.</Trans>
        </li>
      </ul>
      <Button
        size="wrap"
        ref={triggerRef}
        variant="destructive"
        aria-busy={opening}
        aria-disabled={opening}
        onClick={() => void start()}
      >
        <Trans>Delete account…</Trans>
      </Button>
      <AlertDialog
        open={open && !hidden}
        onOpenChange={(next) => {
          if (!next && pending) return;
          setOpen(next);
        }}
      >
        {/* Opened after the sudo dialog, not by a trigger: return focus to the button
            explicitly. Not while it is hidden for the sudo dialog: that would pull the
            focus out of it, to a button behind that modal. */}
        <AlertDialogContent size="md" finalFocus={hidden ? false : triggerRef}>
          <form
            noValidate
            onSubmit={(event) => void handleSubmit(event)}
            className="flex min-w-0 flex-col gap-4"
          >
            <AlertDialogTitle>
              <Trans>Delete your account permanently?</Trans>
            </AlertDialogTitle>
            <AlertDialogDescription>
              <Trans>
                This cannot be undone. Your account, its keys and its sign-in methods are removed,
                and every session ends. The activity log keeps your entries as those of a deleted
                user.
              </Trans>
            </AlertDialogDescription>
            {passkeyOffered && (
              <fieldset className="flex min-w-0 flex-col gap-2">
                <legend className="mb-1 text-sm font-medium">
                  <Trans>Confirm the deletion with</Trans>
                </legend>
                {(["password", "passkey"] as const).map((candidate) => (
                  <label
                    key={candidate}
                    htmlFor={`${id}-method-${candidate}`}
                    className="flex min-h-6 w-fit cursor-pointer items-center gap-2 text-sm"
                  >
                    <input
                      id={`${id}-method-${candidate}`}
                      type="radio"
                      name="method"
                      className={checkboxClass}
                      checked={method === candidate}
                      onChange={() => {
                        setMethod(candidate);
                        setErrors({});
                        setFailure(undefined);
                      }}
                    />
                    {candidate === "password" ? t`Password` : t`Passkey`}
                  </label>
                ))}
              </fieldset>
            )}
            {hasPassword && !usePasskey && (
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
                  aria-describedby={
                    errors.password !== undefined ? `${id}-password-error` : undefined
                  }
                />
                {fieldError("password")}
              </div>
            )}
            <div className="flex flex-col gap-2">
              <Label htmlFor={`${id}-confirmation`} className="block leading-snug break-words">
                <Trans>
                  Type your username <span className="font-semibold">{account.username}</span> to
                  confirm
                </Trans>
              </Label>
              <Input
                ref={confirmationRef}
                id={`${id}-confirmation`}
                name="confirmation"
                autoComplete="off"
                autoCapitalize="none"
                spellCheck={false}
                className="h-10"
                aria-invalid={errors.confirmation !== undefined}
                aria-describedby={
                  errors.confirmation !== undefined ? `${id}-confirmation-error` : undefined
                }
              />
              {fieldError("confirmation")}
            </div>
            {failure !== undefined && (
              <p role="alert" className="text-sm break-words text-destructive">
                {failure}
              </p>
            )}
            <AlertDialogFooter>
              <AlertDialogClose render={<Button type="button" variant="outline" />}>
                <Trans>Cancel</Trans>
              </AlertDialogClose>
              <Button
                size="wrap"
                type="submit"
                variant="destructive-solid"
                aria-busy={pending}
                aria-disabled={pending}
              >
                {pending ? <Trans>Deleting…</Trans> : <Trans>Delete account permanently</Trans>}
              </Button>
            </AlertDialogFooter>
          </form>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
