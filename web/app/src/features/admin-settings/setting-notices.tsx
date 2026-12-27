// What a choice in the settings means beyond its label: which data leaves the
// panel and who receives it (SPEC-0010 D56, OI-6), or what goes wrong with it.
// Every integration uses the same line, right at the switch or choice, before
// anything is saved.
import { Trans } from "@lingui/react/macro";
import { ShieldAlertIcon } from "lucide-react";
import type { ReactNode } from "react";
import type { SettingKey } from "@/features/admin-settings/settings-model";

interface NoticeProps {
  /** Marks the notice for the tests. */
  name: string;
  /** For the `aria-describedby` of the control, unless its row carries the ID already. */
  id?: string | undefined;
  children: ReactNode;
}

/** One warning line under a control. */
export function SettingWarning({ name, id, children }: NoticeProps) {
  return (
    <p id={id} className="flex items-start gap-2 text-sm" data-warning={name}>
      <ShieldAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
      <span className="min-w-0 break-words">{children}</span>
    </p>
  );
}

/** The one line every integration shows: which data leaves the panel, and to whom. */
export function DataNotice({ name, id, children }: NoticeProps) {
  return (
    <SettingWarning name={name} id={id}>
      <strong className="font-medium">
        <Trans>What leaves the panel:</Trans>
      </strong>{" "}
      {children}
    </SettingWarning>
  );
}

/** The mail services that get every mail in full; names, never translated. */
export const MAIL_SERVICES: Readonly<Record<string, string>> = {
  mailgun: "Mailgun",
  postmark: "Postmark",
  mandrill: "Mandrill",
};

/**
 * The notice of a setting for the value its control shows, saved or not. A
 * function and no component: a row lays itself out by whether there is one.
 */
export function settingNotice(setting: SettingKey, value: string | boolean): ReactNode {
  switch (`${setting}=${value}`) {
    case "mail.encryption=none":
      return (
        <SettingWarning name="mail-unencrypted">
          <Trans>
            Mails, reset links and the SMTP password are sent unencrypted. Use this only for a relay
            on the same machine.
          </Trans>
        </SettingWarning>
      );
    case "mail.transport=log":
      return (
        <SettingWarning name="mail-log">
          <Trans>
            Nobody receives a mail: the panel only notes in its log that there was one. Users get no
            password reset and no account setup mail.
          </Trans>
        </SettingWarning>
      );
    case "mail.transport=sendmail":
      return (
        <SettingWarning name="mail-sendmail">
          <Trans>
            Needs the program /usr/sbin/sendmail on the system the panel runs in. The container
            image of Halvo does not include it.
          </Trans>
        </SettingWarning>
      );
    case "auth.captcha=turnstile":
      return (
        <DataNotice name="captcha-turnstile">
          <Trans>
            Visitors of the sign-in, reset and setup pages load a script from Cloudflare, and
            Cloudflare receives data about them, such as their IP address and browser. Mention this
            in your privacy policy. Visitors whose browser, extension or network blocks Cloudflare
            cannot sign in with a password. Proof of work needs no third party.
          </Trans>
        </DataNotice>
      );
    case "auth.captcha=recaptcha":
      return (
        <DataNotice name="captcha-recaptcha">
          <Trans>
            Visitors of the sign-in, reset and setup pages load a script from Google, and Google
            receives data about them, such as their IP address and browser. The panel has Google
            check each answer but never passes on the visitor's address. Mention this in your
            privacy policy. Visitors whose browser, extension or network blocks Google cannot sign
            in with a password. Proof of work needs no third party.
          </Trans>
        </DataNotice>
      );
    case "app.avatars.provider=gravatar":
      return (
        <DataNotice name="avatars-gravatar">
          <Trans>
            When somebody looks at a user, the panel sends gravatar.com a hash (SHA-256) of that
            user's email address. Gravatar sees the address of the panel, never that of a visitor.
          </Trans>
        </DataNotice>
      );
    case "app.avatars.provider=uiavatars":
      return (
        <DataNotice name="avatars-uiavatars">
          <Trans>
            When somebody looks at a user, the panel sends ui-avatars.com that user's two initials
            and a color derived from the user ID. The service sees the address of the panel, never
            that of a visitor.
          </Trans>
        </DataNotice>
      );
    // The switch says it in both positions: before it is turned on, too.
    case "integrations.paste.enabled=true":
    case "integrations.paste.enabled=false":
      return (
        <DataNotice name="paste">
          <Trans>
            The text an admin uploads, after seeing it in full: up to 1,000 lines of a panel log or
            the diagnostics of a node, without passwords and keys. It goes to the paste service
            below, which also sees the address of the panel. Whoever has the link can usually read
            it until it expires.
          </Trans>
        </DataNotice>
      );
  }
  const service = setting === "mail.transport" ? MAIL_SERVICES[String(value)] : undefined;
  if (service === undefined) return null;
  return (
    <DataNotice name="mail-service">
      <Trans>
        {service} receives every mail in full: the recipient's address, the text and the links in
        it, for example to reset a password.
      </Trans>
    </DataNotice>
  );
}
