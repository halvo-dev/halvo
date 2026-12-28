// TASK-0594: the password reset mail for another user (`admin.users.password_reset`,
// sudo). Not offered while the account setup is open: the panel refuses it then,
// and the setup mail does the same job (the section "Account setup").
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { SudoConfirmDialog } from "@/features/account/account-ui";
import { useMailSetup } from "@/features/admin-settings/settings-model";
import { type AdminUser, userKeys } from "@/features/admin-users/user-queries";
import { ActionRow } from "@/features/admin-users/user-ui";
import { ApiError, api, isApiError, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatWait } from "@/lib/format";

export function PasswordResetRow({
  target,
  onStatus,
}: {
  target: AdminUser;
  onStatus: (message: string) => void;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const mail = useMailSetup();
  const [open, setOpen] = useState(false);
  /** The panel says the setup is open: the page is old. */
  const outdated = useRef(false);
  const { email, username } = target;

  async function send() {
    await unwrap(
      api.POST("/api/application/users/{user_id}/password-reset", {
        params: { path: { user_id: target.id } },
      }),
    );
    onStatus(t`A mail to reset the password was sent to ${email}.`);
  }

  function refusal(error: unknown): string {
    if (isApiError(error, "conflict")) {
      outdated.current = true;
      return t`${username} has not finished the account setup. Send the setup mail again instead.`;
    }
    if (error instanceof ApiError && error.code === "rate_limited") {
      if (error.retryAfterSeconds === undefined) {
        return t`Too many reset mails were requested for this address or by you. Try again later.`;
      }
      const wait = formatWait(error.retryAfterSeconds, i18n.locale);
      return t`Too many reset mails were requested for this address or by you. Try again in ${wait}.`;
    }
    return failureText(i18n, error, t`The mail could not be sent. Try again.`);
  }

  function changeOpen(next: boolean) {
    setOpen(next);
    if (next || !outdated.current) return;
    outdated.current = false;
    // Only now: with the setup open the page offers the setup mail instead of
    // this row, and the reason in the dialog would be gone with it.
    void queryClient.invalidateQueries({ queryKey: userKeys.detail(target.id) });
  }

  return (
    <>
      <ActionRow
        title={t`Password reset`}
        text={
          mail === "missing" ? (
            <>
              <Trans>No mail server is set up, so no reset mail can be sent.</Trans>{" "}
              <Link to="/admin/settings/mail" className="underline underline-offset-3">
                <Trans>Open the mail settings</Trans>
              </Link>
            </>
          ) : (
            t`Sends the user a link to choose a new password themselves.`
          )
        }
      >
        {mail !== "missing" && (
          <Button variant="outline" onClick={() => setOpen(true)}>
            <Trans>Send reset mail</Trans>
          </Button>
        )}
      </ActionRow>
      <SudoConfirmDialog
        open={open}
        onOpenChange={changeOpen}
        title={t`Send ${username} a mail to reset the password?`}
        description={
          <>
            <p>
              <Trans>
                The mail goes to <span className="break-all text-foreground">{email}</span>. The
                link in it replaces the link of an earlier reset mail.
              </Trans>
            </p>
            <p>
              <Trans>The current password works until the user has chosen a new one.</Trans>
            </p>
          </>
        }
        confirmLabel={t`Send reset mail`}
        pendingLabel={t`Sending…`}
        destructive={false}
        failureText={refusal}
        onConfirm={send}
      />
    </>
  );
}
