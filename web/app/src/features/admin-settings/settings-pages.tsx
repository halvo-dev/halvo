// `/admin/settings` and `/admin/settings/mail` (SPEC-0008 AC-14, D11, D14,
// D19, D20; SPEC-0010 AC-06, D16–D18; P-BASE-04, P-CROSS-04): every catalog
// key in its section (settings-groups.ts), the branding files, the mail
// transport with its write-only secrets, the test mail and the instance
// toggle per notification mail.
import { Trans, useLingui } from "@lingui/react/macro";
import { Link, useLocation } from "@tanstack/react-router";
import { MailWarningIcon } from "lucide-react";
import { Fragment, type ReactNode } from "react";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Disclosure } from "@/features/admin/admin-ui";
import { BrandingSection } from "@/features/admin-settings/branding-section";
import { CompatDescription } from "@/features/admin-settings/compat-section";
import { MailDeliveryStatusSection } from "@/features/admin-settings/mail-status";
import {
  SettingsDraftScope,
  SettingsForm,
  useShownSetting,
} from "@/features/admin-settings/settings-form";
import { SettingsFrame } from "@/features/admin-settings/settings-frame";
import {
  areaOfHash,
  captchaKeys,
  MAIL_PAGE_SECTIONS,
  mailServerKeys,
  offeredValues,
  type SettingsSection,
  sectionKeys,
  shownAreas,
} from "@/features/admin-settings/settings-groups";
import {
  catalogEntry,
  currentValue,
  findSetting,
  missingMailKeys,
  type SettingsList,
} from "@/features/admin-settings/settings-model";
import { useSettingText } from "@/features/admin-settings/settings-text";
import { IntegrationState, TelemetrySection } from "@/features/admin-settings/telemetry-section";
import { TestMailSection } from "@/features/admin-settings/test-mail";

export function GeneralSettingsPage() {
  const { t } = useLingui();
  const title = useSectionTitle();
  // TASK-0305 round 2: one area at a time (density rule 1), named by the
  // hash so each area and each old section link stays a deep link.
  const area = areaOfHash(useLocation({ select: (location) => location.hash }));
  const sections = shownAreas().find((entry) => entry.id === area)?.sections ?? [];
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
          <div className="flex min-w-0 flex-col gap-5" data-settings-area-panel={area}>
            {area === "integrations" && <IntegrationsIntro />}
            {sections.map((section) => (
              <Fragment key={section}>
                <AreaSection section={section} title={title(section)} settings={settings} />
                {section === "appearance" && <BrandingSection />}
              </Fragment>
            ))}
          </div>
        </SettingsDraftScope>
      )}
    </SettingsFrame>
  );
}

/** One section of an area: its form, or its own card where a save bar is not enough. */
function AreaSection({
  section,
  title,
  settings,
}: {
  section: SettingsSection;
  title: string;
  settings: SettingsList;
}) {
  if (section === "captcha") return <CaptchaForm title={title} settings={settings} />;
  if (section === "telemetry") return <TelemetrySection title={title} settings={settings} />;
  let state: ReactNode;
  if (section === "avatars") {
    const provider = currentValue(findSetting(settings, "app.avatars.provider"));
    state = <IntegrationState on={provider !== "initials"} />;
  } else if (section === "paste") {
    const enabled = currentValue(findSetting(settings, "integrations.paste.enabled"));
    state = <IntegrationState on={enabled === true} />;
  }
  return (
    <SettingsForm
      form={section}
      title={title}
      description={<SectionDescription section={section} />}
      state={state}
      keys={sectionKeys(section)}
      settings={settings}
    />
  );
}

/** What the area is, and the services that are set up where they are used. */
function IntegrationsIntro() {
  const linkClass = "text-primary underline underline-offset-4";
  return (
    <p className="max-w-[72ch] text-sm text-pretty break-words text-muted-foreground">
      <Trans>
        Services outside this panel. All are off until a root admin turns them on, and each one says
        what it receives. The{" "}
        <Link to="/admin/settings" hash="sign-in" hashScrollIntoView={false} className={linkClass}>
          captcha
        </Link>
        , the{" "}
        <Link to="/admin/settings/mail" className={linkClass}>
          mail service
        </Link>{" "}
        and the{" "}
        <Link to="/admin/identity-providers" className={linkClass}>
          sign-in providers
        </Link>{" "}
        have their own pages.
      </Trans>
    </p>
  );
}

/** The section headings (also the jump links); the existing names stay for the e2e and unit specs. */
function useSectionTitle() {
  const { t } = useLingui();
  return (section: SettingsSection): string => {
    switch (section) {
      case "general":
        return t`General`;
      case "updates":
        return t`Updates`;
      case "appearance":
        return t`Appearance`;
      case "sign-in":
        return t`Sign-in`;
      case "captcha":
        return t`Sign-in protection`;
      case "servers":
        return t`Game servers`;
      case "databases":
        return t`Databases`;
      case "proxies":
        return t`Proxies and client addresses`;
      case "backups":
        return t`Backups`;
      case "logs":
        return t`Panel log`;
      case "activity":
        return t`Activity log`;
      case "webhooks":
        return t`Webhooks`;
      case "api":
        return t`API rate limits`;
      case "compat":
        return t`API compatibility`;
      case "daemon":
        return t`Daemon connection`;
      case "avatars":
        return t`Profile pictures`;
      case "paste":
        return t`Log and diagnostics upload`;
      case "telemetry":
        return t`Telemetry`;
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
    case "servers":
      return <Trans>What users may do, and limits that hold for every server.</Trans>;
    case "databases":
      return <Trans>Databases that belong to a server, on the database hosts you added.</Trans>;
    case "avatars":
      return <Trans>What users see next to a name.</Trans>;
    case "paste":
      return (
        <Trans>
          Turns a panel log or the diagnostics of a node into a link you can share, for example to
          get help. Halvo names no service of its own.
        </Trans>
      );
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
    case "compat":
      return <CompatDescription />;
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
      <Disclosure data-captcha-help="" label={<Trans>What the choices mean</Trans>}>
        <span className="mt-1 flex flex-col gap-2 ps-5.5">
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
          {offeredValues(catalogEntry("auth.captcha")).includes("recaptcha") && (
            <span>
              <Trans>
                <strong className="font-medium text-foreground">Google reCAPTCHA</strong> (opt-in):
                the sign-in pages load a script from Google, and Google receives data about every
                visitor. Needs a site key and a secret key for reCAPTCHA v2 invisible.
              </Trans>
            </span>
          )}
        </span>
      </Disclosure>
    </span>
  );
}

/** The captcha with the settings of the chosen kind; the other kinds behind a disclosure. */
function CaptchaForm({ title, settings }: { title: string; settings: SettingsList }) {
  const kind = useShownSetting(settings, "auth.captcha");
  const { used, other } = captchaKeys(String(kind));
  return (
    <SettingsForm
      form="captcha"
      title={title}
      description={<SectionDescription section="captcha" />}
      keys={used}
      settings={settings}
      more={{ label: <Trans>Settings of the other captcha kinds</Trans>, keys: other }}
    />
  );
}

/** The mail server fields: those of the chosen transport, the other services behind a disclosure. */
function MailServerForm({ title, settings }: { title: string; settings: SettingsList }) {
  const transport = useShownSetting(settings, "mail.transport");
  const { used, other } = mailServerKeys(String(transport));
  return (
    <SettingsForm
      form="mail-server"
      title={title}
      description={<SectionDescription section="mail-server" />}
      keys={used}
      settings={settings}
      more={{ label: <Trans>Other mail services</Trans>, keys: other }}
    />
  );
}

/** Names what the saved transport still needs, so the way out is not a guess. */
function MailMissing({ settings }: { settings: SettingsList }) {
  const { i18n } = useLingui();
  const settingText = useSettingText();
  const missing = missingMailKeys(settings);
  if (missing.length === 0) return null;
  const list = new Intl.ListFormat(i18n.locale, { type: "conjunction" }).format(
    missing.map((key) => settingText.text(key).label),
  );
  return (
    <Alert data-empty="mail">
      <MailWarningIcon aria-hidden="true" />
      <AlertTitle>
        <Trans>Mail is not set up</Trans>
      </AlertTitle>
      <AlertDescription>
        <Trans>
          Halvo sends no mails yet: no password reset, no account setup and no notifications. Still
          missing: {list}.
        </Trans>
      </AlertDescription>
    </Alert>
  );
}

export function MailSettingsPage() {
  const { t } = useLingui();
  const title = useSectionTitle();
  const keys = MAIL_PAGE_SECTIONS.flatMap((section) => sectionKeys(section));
  return (
    <SettingsFrame
      title={t`Mail settings`}
      description={<Trans>How account, password and notification mails go out.</Trans>}
    >
      {(settings) => (
        <>
          <MailMissing settings={settings} />
          <SettingsDraftScope keys={keys} settings={settings}>
            {/* TASK-0305 round 2: two columns from 1280 px (rule 3) instead of a
                four-entry section nav: the connection on the left, trying it and
                its delivery state on the right; the notification switches below
                over the full width. No shared bottom edge: the form is much
                longer, and an empty stretch inside a card says nothing. */}
            <div className="grid min-w-0 gap-5 xl:grid-cols-2 xl:items-start" data-mail-columns="">
              <div className="flex min-w-0 flex-col gap-5">
                <MailServerForm title={title("mail-server")} settings={settings} />
              </div>
              {/* Stays in view beside the long form: change, save, test. */}
              <div className="flex min-w-0 flex-col gap-5 xl:sticky xl:top-[calc(var(--shell-top,4.25rem)+1.5rem)]">
                <TestMailSection settings={settings} />
                {/* SPEC-0012 D45(10) (TASK-0118): whether mails actually go out. */}
                <MailDeliveryStatusSection settings={settings} />
              </div>
            </div>
            <SettingsForm
              form="notifications"
              title={title("notifications")}
              description={<SectionDescription section="notifications" />}
              keys={sectionKeys("notifications")}
              settings={settings}
              columns
            />
          </SettingsDraftScope>
        </>
      )}
    </SettingsFrame>
  );
}
