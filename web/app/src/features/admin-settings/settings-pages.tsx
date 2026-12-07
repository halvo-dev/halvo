// `/admin/settings` and `/admin/settings/mail` (SPEC-0008 AC-14, D11, D14,
// D19, D20; SPEC-0010 AC-06, D16–D18; P-BASE-04, P-CROSS-04): every catalog
// key in its section (settings-groups.ts), the branding files, the SMTP
// connection with the write-only password, the test mail and the instance
// toggle per notification mail.
import { Trans, useLingui } from "@lingui/react/macro";
import { useLocation } from "@tanstack/react-router";
import { ChevronRightIcon, MailWarningIcon } from "lucide-react";
import { Fragment } from "react";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { BrandingSection } from "@/features/admin-settings/branding-section";
import { MailDeliveryStatusSection } from "@/features/admin-settings/mail-status";
import { SettingsDraftScope, SettingsForm } from "@/features/admin-settings/settings-form";
import { SettingsFrame } from "@/features/admin-settings/settings-frame";
import {
  areaOfHash,
  MAIL_PAGE_SECTIONS,
  SETTINGS_AREAS,
  type SettingsSection,
  sectionKeys,
} from "@/features/admin-settings/settings-groups";
import { mailConfigured } from "@/features/admin-settings/settings-model";
import { TestMailSection } from "@/features/admin-settings/test-mail";

export function GeneralSettingsPage() {
  const { t } = useLingui();
  const title = useSectionTitle();
  // TASK-0305 round 2: one area at a time (density rule 1), named by the
  // hash so each area and each old section link stays a deep link.
  const area = areaOfHash(useLocation({ select: (location) => location.hash }));
  const sections = SETTINGS_AREAS.find((entry) => entry.id === area)?.sections ?? [];
  const keys = sections.flatMap((section) => sectionKeys(section));
  return (
    <SettingsFrame
      title={t`Settings`}
      description={<Trans>Instance-wide settings. Values set by the environment are locked.</Trans>}
    >
      {(settings) => (
        // A new scope per area: its own drafts and save bar. Leaving an area
        // with unsaved changes asks first (the frame's unsaved-changes guard).
        <SettingsDraftScope key={area} keys={keys} settings={settings}>
          <div className="flex min-w-0 flex-col gap-6" data-settings-area-panel={area}>
            {sections.map((section) => (
              <Fragment key={section}>
                <SettingsForm
                  form={section}
                  title={title(section)}
                  description={<SectionDescription section={section} />}
                  keys={sectionKeys(section)}
                  settings={settings}
                />
                {section === "appearance" && <BrandingSection />}
              </Fragment>
            ))}
          </div>
        </SettingsDraftScope>
      )}
    </SettingsFrame>
  );
}

/** The section headings (also the jump links); the existing names stay for the e2e and unit specs. */
function useSectionTitle() {
  const { t } = useLingui();
  return (section: SettingsSection): string => {
    switch (section) {
      case "general":
        return t`General`;
      case "appearance":
        return t`Appearance`;
      case "sign-in":
        return t`Sign-in`;
      case "captcha":
        return t`Sign-in protection`;
      case "proxies":
        return t`Proxies and client addresses`;
      case "backups":
        return t`Backups`;
      case "activity":
        return t`Activity log`;
      case "webhooks":
        return t`Webhooks`;
      case "api":
        return t`API rate limits`;
      case "daemon":
        return t`Daemon connection`;
      case "mail-server":
        return t`Mail server`;
      case "notifications":
        return t`Notification mails`;
    }
  };
}

function SectionDescription({ section }: { section: SettingsSection }) {
  switch (section) {
    case "appearance":
      return <Trans>Defaults for every user until they choose their own.</Trans>;
    case "sign-in":
      return (
        <Trans>Only root admins can change these settings, after confirming their identity.</Trans>
      );
    case "captcha":
      return <CaptchaChoices />;
    case "proxies":
      return (
        <Trans>
          The client address decides every per-address limit and the addresses in the activity log.
          Only root admins can change these settings, after confirming their identity.
        </Trans>
      );
    case "mail-server":
      return (
        <Trans>
          Only root admins can change the mail server connection, after confirming their identity.
          Every admin who may change settings can change the sender name.
        </Trans>
      );
    case "api":
      return (
        <Trans>Requests per minute; more requests are answered with “too many requests”.</Trans>
      );
    case "notifications":
      return (
        <Trans>
          Turn a mail off to stop it for everyone. Test mails, account setup and password reset
          mails are always sent.
        </Trans>
      );
    default:
      return null;
  }
}

/**
 * SPEC-0009 D15, D59: what each captcha choice means. Off is the default,
 * proof of work the recommended local choice, Turnstile opt-in because visitor
 * data goes to Cloudflare. Root-only (D49): the panel asks for sudo.
 */
function CaptchaChoices() {
  return (
    <span className="flex flex-col gap-2">
      <span>
        <Trans>
          A captcha slows down automated sign-in attempts and mass requests for reset and setup
          mails.
        </Trans>
      </span>
      {/* Density rule 5: the three choices are help for the decision, not
          something to read on every visit, so they sit behind a disclosure. */}
      <details className="group" data-captcha-help="">
        <summary className="inline-flex min-h-8 cursor-pointer list-none items-center gap-1.5 rounded-sm font-medium text-foreground hover:underline hover:underline-offset-4 [&::-webkit-details-marker]:hidden">
          <ChevronRightIcon
            aria-hidden="true"
            className="size-4 shrink-0 transition-transform group-open:rotate-90 motion-reduce:transition-none"
          />
          <Trans>What the choices mean</Trans>
        </summary>
        <span className="mt-1 flex flex-col gap-2 pl-5.5">
          <span>
            <Trans>
              <strong className="font-medium text-foreground">Off</strong> (default): no check.
            </Trans>
          </span>
          <span>
            <Trans>
              <strong className="font-medium text-foreground">Proof of work</strong> (recommended):
              the visitor's browser solves a small computing task in the background. Everything
              stays on your panel; no third party is involved.
            </Trans>
          </span>
          <span>
            <Trans>
              <strong className="font-medium text-foreground">Cloudflare Turnstile</strong>{" "}
              (opt-in): the sign-in pages load a script from Cloudflare, and Cloudflare receives
              data about every visitor. Needs a site key and a secret key from Cloudflare.
            </Trans>
          </span>
        </span>
      </details>
      <span>
        <Trans>Only root admins can change these settings, after confirming their identity.</Trans>
      </span>
    </span>
  );
}

export function MailSettingsPage() {
  const { t } = useLingui();
  const title = useSectionTitle();
  const keys = MAIL_PAGE_SECTIONS.flatMap((section) => sectionKeys(section));
  return (
    <SettingsFrame
      title={t`Mail settings`}
      description={<Trans>The mail server for account, password and notification mails.</Trans>}
    >
      {(settings) => (
        <>
          {!mailConfigured(settings) && (
            <Alert data-empty="mail">
              <MailWarningIcon aria-hidden="true" />
              <AlertTitle>
                <Trans>Mail is not set up</Trans>
              </AlertTitle>
              <AlertDescription>
                <Trans>
                  Until an SMTP server is saved, Halvo sends no mails: no password reset, no account
                  setup and no notifications.
                </Trans>
              </AlertDescription>
            </Alert>
          )}
          <SettingsDraftScope keys={keys} settings={settings}>
            {/* TASK-0305 round 2: two columns from 1280 px (rule 3) instead of a
                four-entry section nav: the connection on the left; trying it,
                its delivery state and the notification switches on the right. */}
            <div className="card-row grid min-w-0 gap-6 xl:grid-cols-2" data-mail-columns="">
              <div className="flex min-w-0 flex-col gap-6">
                <SettingsForm
                  form="mail-server"
                  title={title("mail-server")}
                  description={<SectionDescription section="mail-server" />}
                  keys={sectionKeys("mail-server")}
                  settings={settings}
                />
              </div>
              <div className="flex min-w-0 flex-col gap-6">
                <TestMailSection configured={mailConfigured(settings)} />
                {/* SPEC-0012 D45(10) (TASK-0118): whether mails actually go out. */}
                <MailDeliveryStatusSection />
                <SettingsForm
                  form="notifications"
                  title={title("notifications")}
                  description={<SectionDescription section="notifications" />}
                  keys={sectionKeys("notifications")}
                  settings={settings}
                />
              </div>
            </div>
          </SettingsDraftScope>
        </>
      )}
    </SettingsFrame>
  );
}
