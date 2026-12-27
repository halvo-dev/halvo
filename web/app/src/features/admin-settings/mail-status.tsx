// The mail delivery status of SPEC-0008 D63 (SPEC-0012 D45(10); TASK-0118):
// whether mails go out, and after failures the count, the pause of the
// backoff and the stage, reply code and scrubbed detail of the last one.
// Shown on the mail settings page and in the setup wizard's SMTP step. The
// detail is plain text (T-B07).
import type { MessageDescriptor } from "@lingui/core";
import { msg } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { CircleCheckIcon, MailXIcon } from "lucide-react";
import { Fact, Facts } from "@/components/facts";
import { SettingsSection } from "@/components/layout/settings-layout";
import { Callout } from "@/components/ui/callout";
import { AdminQueryFrame } from "@/features/admin/admin-ui";
import { useMailFailureText } from "@/features/admin-settings/mail-failure";
import {
  mailConfigured,
  type SettingsList,
  savedTransport,
} from "@/features/admin-settings/settings-model";
import { api, type MailDeliveryStatus, problemCodeFromType, unwrap } from "@/lib/api";
import { formatDateTime } from "@/lib/format";

export const mailStatusQueryOptions = {
  queryKey: ["settings", "mail-status"] as const,
  queryFn: () => unwrap(api.GET("/api/application/settings/mail/status")),
  retry: false,
} as const;

const STAGE_LABELS: Record<NonNullable<MailDeliveryStatus["stage"]>, MessageDescriptor> = {
  connect: msg`connecting to the server`,
  tls: msg`starting TLS`,
  greeting: msg`waiting for the server greeting`,
  ehlo: msg`introducing (EHLO)`,
  starttls: msg`switching to TLS (STARTTLS)`,
  auth: msg`signing in`,
  mail_from: msg`sending the sender address`,
  rcpt: msg`sending the recipient address`,
  data: msg`sending the mail`,
};

function MailStatusView({
  status,
  settings,
}: {
  status: MailDeliveryStatus;
  settings: SettingsList | undefined;
}) {
  const { t, i18n } = useLingui();
  const failureOf = useMailFailureText();
  const transport = settings === undefined ? "smtp" : savedTransport(settings);
  if (status.failures === 0 && status.failed_at === null) {
    // The panel counts failures only, so none is no proof that a mail went out.
    if (settings !== undefined && !mailConfigured(settings)) {
      return (
        <p className="text-sm break-words text-muted-foreground" data-mail-status="off">
          <Trans>No mails are sent while mail is not set up.</Trans>
        </p>
      );
    }
    if (transport === "log") {
      return (
        <p className="text-sm break-words text-muted-foreground" data-mail-status="off">
          <Trans>No mails are sent: the panel only notes them in its log.</Trans>
        </p>
      );
    }
    return (
      <p className="flex items-start gap-2 text-sm" data-mail-status="ok">
        <CircleCheckIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-success" />
        <Trans>Mails are being delivered. No failure since the last change.</Trans>
      </p>
    );
  }
  const count = new Intl.NumberFormat(i18n.locale).format(status.failures);
  const reason =
    status.error_type === null
      ? undefined
      : failureOf(transport, problemCodeFromType(status.error_type), status.code);
  const paused =
    status.paused_until !== null && Date.parse(status.paused_until) > Date.now()
      ? formatDateTime(status.paused_until, i18n.locale)
      : undefined;
  const waits =
    paused !== undefined ? (
      <Trans>Halvo waits until {paused} before it tries again.</Trans>
    ) : undefined;
  // TASK-0309 (density rule 10): the cause (or, without one, the pause)
  // stays visible; the pause, time, stage and server reply sit behind
  // "Details". A status read on load, not a reaction to an action: no live
  // region.
  return (
    <Callout
      variant="destructive"
      data-mail-status="failing"
      icon={<MailXIcon aria-hidden="true" />}
      title={
        status.failures === 1
          ? t`The last attempt to send mail failed`
          : t`The last ${count} attempts to send mail failed`
      }
      description={reason ?? waits}
      detailsLabel={<Trans>Details</Trans>}
      details={
        <>
          {reason !== undefined && waits !== undefined && <p>{waits}</p>}
          <div className="w-full min-w-0 break-words">
            <Facts>
              {status.failed_at !== null && (
                <Fact label={t`Last failure`}>{formatDateTime(status.failed_at, i18n.locale)}</Fact>
              )}
              {status.stage !== null && (
                <Fact label={t`Failed while`}>{i18n._(STAGE_LABELS[status.stage])}</Fact>
              )}
              {status.code !== null && (
                <Fact label={t`Server reply code`}>{String(status.code)}</Fact>
              )}
              {status.detail !== null && status.detail !== "" && (
                <Fact label={t`Server reply`}>
                  <span className="font-mono text-xs break-all" data-mail-detail>
                    {status.detail}
                  </span>
                </Fact>
              )}
            </Facts>
          </div>
        </>
      }
    />
  );
}

/**
 * The status as a section (settings page) or bare (inside the setup wizard).
 * With the settings it also says when no mail is sent at all.
 */
export function MailDeliveryStatusSection({
  bare = false,
  settings,
}: {
  bare?: boolean;
  settings?: SettingsList;
}) {
  const { t } = useLingui();
  const status = useQuery(mailStatusQueryOptions);
  const body = (
    <AdminQueryFrame
      query={status}
      loadingLabel={t`Loading the delivery status…`}
      errorTitle={t`The delivery status could not be loaded`}
      noAccess={<Trans>You do not have permission to see the delivery status.</Trans>}
    >
      {(data) => <MailStatusView status={data} settings={settings} />}
    </AdminQueryFrame>
  );
  if (bare) return body;
  return (
    <SettingsSection
      id="settings-delivery"
      title={t`Delivery status`}
      description={<Trans>Whether Halvo could hand its mails over.</Trans>}
    >
      <div className="px-4 py-3.5 sm:px-[1.4375rem]">{body}</div>
    </SettingsSection>
  );
}
