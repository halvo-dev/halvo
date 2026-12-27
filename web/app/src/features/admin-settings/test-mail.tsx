// The test mail (SPEC-0008 D19): sent synchronously through the saved mail
// transport within 15 s. A failed send is a 200 with `ok: false`, a problem
// type and the answer of the mail server or service as `detail` (never
// credentials), rendered as text
// (T-B07). Not configured is the 409 `mail_not_configured`.
import { Trans, useLingui } from "@lingui/react/macro";
import { CircleAlertIcon, CircleCheckIcon, SendIcon } from "lucide-react";
import { type FormEvent, useId, useRef, useState } from "react";
import { SettingsSection } from "@/components/layout/settings-layout";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { providerStatus, useMailFailureText } from "@/features/admin-settings/mail-failure";
import { useDirtyForms } from "@/features/admin-settings/settings-frame";
import {
  type MailTestResult,
  mailConfigured,
  type SettingsList,
  savedTransport,
} from "@/features/admin-settings/settings-model";
import { useSettingText } from "@/features/admin-settings/settings-text";
import { ApiError, api, problemCodeFromType, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

const ADDRESS_MAX = 254;

type TestState =
  | { state: "idle" }
  | { state: "sending" }
  | { state: "done"; to: string; transport: string; result: MailTestResult }
  | { state: "error"; message: string };

export function TestMailSection({ settings }: { settings: SettingsList }) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const settingText = useSettingText();
  const failureOf = useMailFailureText();
  const configured = mailConfigured(settings);
  const transport = savedTransport(settings);
  const id = useId();
  const inputRef = useRef<HTMLInputElement>(null);
  const { dirty } = useDirtyForms();
  const [to, setTo] = useState(user?.email ?? "");
  const [fieldError, setFieldError] = useState<string | undefined>(undefined);
  const [test, setTest] = useState<TestState>({ state: "idle" });
  const sending = test.state === "sending";
  const unsaved = dirty.has("settings");
  // Sending is a change for the panel (admin.settings.manage); there is
  // nothing to read here without it.
  const allowed = canPerform(user, "admin.settings.manage");

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (sending) return;
    const address = to.trim();
    if (!/^[^\s@]+@[^\s@]+$/.test(address) || [...address].length > ADDRESS_MAX) {
      setFieldError(t`Enter the email address that should receive the test mail.`);
      inputRef.current?.focus();
      return;
    }
    setFieldError(undefined);
    setTest({ state: "sending" });
    try {
      const result = await unwrap(
        api.POST("/api/application/settings/mail/test", { body: { to: address } }),
      );
      setTest({ state: "done", to: address, transport, result });
    } catch (error) {
      if (error instanceof ApiError && error.fieldErrors.some((f) => f.pointer === "/to")) {
        setTest({ state: "idle" });
        setFieldError(t`Enter the email address that should receive the test mail.`);
        inputRef.current?.focus();
        return;
      }
      setTest({
        state: "error",
        message:
          error instanceof ApiError && error.code === "mail_not_configured"
            ? t`Mail is not set up yet. Fill in the mail server settings and save them first.`
            : failureText(i18n, error, t`The test mail could not be sent. Try again.`),
      });
    }
  }

  // Who took the mail over: the SMTP server, a mail service, or only the log.
  function accepted(by: string, address: string): string {
    if (by === "log") {
      return t`No mail was sent: the panel only noted the test in its log. Choose another mail transport to reach ${address}.`;
    }
    if (by === "smtp") {
      return t`The mail server accepted the test mail for ${address}. Check the inbox and the spam folder.`;
    }
    const service = settingText.enumLabel("mail.transport", by);
    return t`${service} accepted the test mail for ${address}. Check the inbox and the spam folder.`;
  }

  const inputId = `${id}-to`;
  const failedCode =
    test.state === "done" && !test.result.ok && test.result.error_type !== null
      ? problemCodeFromType(test.result.error_type)
      : undefined;
  if (!allowed) return null;
  return (
    <SettingsSection
      id="settings-test-mail"
      title={t`Test mail`}
      description={
        <Trans>
          Sends a short mail through the saved settings and shows the answer it gets. It can take up
          to 15 seconds.
        </Trans>
      }
    >
      <div className="flex min-w-0 flex-col gap-4 px-4 py-4 sm:px-[1.4375rem]">
        {unsaved && (
          <p className="flex items-start gap-2 text-sm" data-warning="unsaved-mail">
            <CircleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
            <span className="min-w-0 break-words">
              <Trans>
                You have unsaved changes to the mail server. The test uses the saved settings; save
                first to test your changes.
              </Trans>
            </span>
          </p>
        )}
        {!configured && (
          <p className="text-sm break-words text-muted-foreground" data-hint="mail-not-configured">
            <Trans>The mail settings are not complete yet, so the test cannot send anything.</Trans>
          </p>
        )}
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => void submit(event)}
          noValidate
          aria-label={t`Test mail`}
        >
          <div className="flex max-w-xl flex-col gap-2">
            <Label htmlFor={inputId}>{t`Recipient`}</Label>
            <Input
              ref={inputRef}
              id={inputId}
              type="email"
              autoComplete="email"
              spellCheck={false}
              className="h-10"
              value={to}
              maxLength={ADDRESS_MAX}
              onChange={(event) => setTo(event.currentTarget.value)}
              aria-invalid={fieldError !== undefined}
              aria-describedby={fieldError !== undefined ? `${inputId}-error` : undefined}
            />
            {fieldError !== undefined && (
              <p id={`${inputId}-error`} className="text-sm break-words text-destructive">
                {fieldError}
              </p>
            )}
          </div>
          <div>
            <Button type="submit" variant="outline" aria-busy={sending} aria-disabled={sending}>
              <SendIcon aria-hidden="true" />
              {sending ? <Trans>Sending…</Trans> : <Trans>Send test mail</Trans>}
            </Button>
          </div>
        </form>
        <div role="status" className="text-sm empty:sr-only">
          {sending && (
            <p className="break-words text-muted-foreground" data-test-result="sending">
              <Trans>Sending the test mail… This can take up to 15 seconds.</Trans>
            </p>
          )}
          {test.state === "done" &&
            (test.result.ok ? (
              <p className="flex items-start gap-2" data-test-result="ok">
                <CircleCheckIcon
                  aria-hidden="true"
                  className="mt-0.5 size-4 shrink-0 text-success"
                />
                <span className="min-w-0 break-words">{accepted(test.transport, test.to)}</span>
              </p>
            ) : (
              <div className="flex flex-col gap-2 text-destructive" data-test-result="failed">
                <p className="flex items-start gap-2">
                  <CircleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
                  <span className="min-w-0 break-words">
                    {failedCode !== undefined
                      ? failureOf(test.transport, failedCode, providerStatus(test.result.detail))
                      : t`The test mail could not be sent.`}
                  </span>
                </p>
                {test.result.detail !== "" && (
                  <div className="flex flex-col gap-1 text-foreground">
                    <p className="text-muted-foreground">
                      <Trans>Answer it got:</Trans>
                    </p>
                    <pre
                      translate="no"
                      className="rounded-md bg-muted p-2 font-mono text-xs break-words whitespace-pre-wrap"
                      data-test-detail
                    >
                      {test.result.detail}
                    </pre>
                  </div>
                )}
              </div>
            ))}
          {test.state === "error" && (
            <p className="break-words text-destructive" data-test-result="error">
              {test.message}
            </p>
          )}
        </div>
      </div>
    </SettingsSection>
  );
}
