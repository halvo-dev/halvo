// Who refused a mail, in words: the panel answers every failed send with
// mail_send_failed, but only SMTP has a mail server. A mail service that
// answers 401 refused the key, so that is what the admin has to correct.
import { useLingui } from "@lingui/react/macro";
import { MAIL_SERVICES } from "@/features/admin-settings/setting-notices";
import { problemMessage } from "@/lib/problem-messages";

/** The HTTP status in the panel's own sentence about a mail service (internal/panel/mail/providers.go). */
export function providerStatus(detail: string): number | null {
  const status = /^The mail provider returned HTTP (\d{3})\./.exec(detail)?.[1];
  return status === undefined ? null : Number(status);
}

export function useMailFailureText() {
  const { t, i18n } = useLingui();
  return (transport: string, code: string, status: number | null): string => {
    const service = MAIL_SERVICES[transport];
    if (code !== "mail_send_failed" || service === undefined) return problemMessage(i18n, code);
    return status === 401
      ? t`${service} refused the stored key. Enter a valid one in the mail settings.`
      : t`${service} did not accept the mail.`;
  };
}
