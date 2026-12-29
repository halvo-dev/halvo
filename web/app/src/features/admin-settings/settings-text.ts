// Labels and hints of the catalog keys (SPEC-0008 D11, D14, D20). The map is
// keyed by every catalog key, so a key added to contracts/settings.yaml fails
// the type check until it has its own text.
import { useLingui } from "@lingui/react/macro";
import type {
  CatalogEntry,
  SettingKey,
  ValueProblem,
} from "@/features/admin-settings/settings-model";
import { localeName } from "@/lib/i18n";

export interface SettingText {
  label: string;
  hint?: string;
}

export function useSettingText() {
  const { t, i18n } = useLingui();
  const n = (value: number | undefined) =>
    value === undefined ? "" : new Intl.NumberFormat(i18n.locale).format(value);
  const texts: Record<SettingKey, SettingText> = {
    "activity.retention_days": {
      label: t`Keep activity for (days)`,
      hint: t`Older activity and audit entries are deleted.`,
    },
    "activity.show_admin_on_servers": {
      label: t`Show admin actions in server activity`,
      hint: t`When on, owners and subusers also see what an admin did on their server. Admin actions are always in the audit log.`,
    },
    "app.avatars.provider": {
      label: t`Source of the pictures`,
      hint: t`Where a picture comes from when the user has not uploaded one. Initials send nothing. With an external service the panel fetches the pictures; the browser never does.`,
    },
    "app.avatars.upload": {
      label: t`Users can upload a profile picture`,
      hint: t`An uploaded picture stays on the panel and wins over the external service. Turning this off hides uploaded pictures without deleting them.`,
    },
    "app.debug": {
      label: t`Debug logging`,
      hint: t`Writes more detail to the panel log. Responses do not change.`,
    },
    "app.default_console_font": {
      label: t`Default console font`,
      hint: t`Used until a user picks their own font.`,
    },
    "app.default_locale": {
      label: t`Default language`,
      hint: t`Used for visitors and new users until they pick their own language.`,
    },
    "app.default_navigation": {
      label: t`Default navigation`,
      hint: t`Sidebar or top bar, until a user picks their own layout.`,
    },
    "app.name": {
      label: t`Panel name`,
      hint: t`Shown in the browser title, in mails and on the login page.`,
    },
    "app.public_url": {
      label: t`Public panel URL`,
      hint: t`HTTPS origin for node commands, mail links and passkeys. Changes apply immediately. Configure DNS and TLS first.`,
    },
    "app.units": {
      label: t`Units`,
      hint: t`Binary (MiB, GiB) or decimal (MB, GB) sizes, until a user picks their own.`,
    },
    "api.rate_limit.application": {
      label: t`Application API requests per minute`,
      hint: t`Limit per application API key.`,
    },
    "api.rate_limit.client": {
      label: t`Client API requests per minute`,
      hint: t`Limit per account API key.`,
    },
    "api.rate_limit.session": {
      label: t`Requests per minute in the browser`,
      hint: t`Limit per signed-in user.`,
    },
    "auth.captcha": {
      label: t`Captcha`,
      hint: t`Asked before sign-in, password reset and account setup mails.`,
    },
    "auth.captcha.pow_difficulty": {
      label: t`Proof-of-work difficulty`,
      hint: t`Each step up doubles the work the visitor's browser does. The default 18 takes about a second on older phones; 22 and above can take minutes there. Only used with proof of work.`,
    },
    "auth.mfa_required": {
      label: t`Require a second factor`,
      hint: t`Users without a second factor must set one up at their next login.`,
    },
    "auth.password_login": {
      label: t`Password login`,
      hint: t`When off, only root admins with a second factor can log in with a password.`,
    },
    "auth.recaptcha.secret_key": {
      label: t`reCAPTCHA secret key`,
      hint: t`From the Google reCAPTCHA console. Only used with Google reCAPTCHA.`,
    },
    "auth.recaptcha.site_key": {
      label: t`reCAPTCHA site key`,
      hint: t`From the Google reCAPTCHA console, for reCAPTCHA v2 invisible. Only used with Google reCAPTCHA.`,
    },
    "auth.turnstile.secret_key": {
      label: t`Turnstile secret key`,
      hint: t`From the Cloudflare dashboard. Only used with Cloudflare Turnstile.`,
    },
    "auth.turnstile.site_key": {
      label: t`Turnstile site key`,
      hint: t`From the Cloudflare dashboard. Only used with Cloudflare Turnstile.`,
    },
    "backups.throttle_limit": {
      label: t`Backups per server in the throttle window`,
      hint: t`More backups of one server within the window are refused.`,
    },
    "backups.throttle_period": {
      label: t`Backup throttle window (seconds)`,
      hint: t`0 turns the backup throttle off.`,
    },
    "compat.cors_origins": {
      label: t`Web pages that may call this API`,
      hint: t`Comma-separated addresses of web pages whose scripts call this API in the browser, for example https://shop.example.com. A tool that runs on a server needs no entry.`,
    },
    "compat.enabled": {
      label: t`Answer tools made for Pterodactyl and Pelican`,
      hint: t`When off, every key in one of these formats is refused. The keys are kept.`,
    },
    "compat.websocket.enabled": {
      label: t`Live console for these tools`,
      hint: t`When off, these tools can still send commands but cannot follow the console.`,
    },
    "daemon.connect_timeout": {
      label: t`Daemon connect timeout (seconds)`,
      hint: t`How long the panel waits for a connection to a node.`,
    },
    "daemon.request_timeout": {
      label: t`Daemon request timeout (seconds)`,
      hint: t`How long the panel waits for a node to answer a request.`,
    },
    "files.editor_max_bytes": {
      label: t`Maximum file editor size (bytes)`,
      hint: t`Larger files cannot be opened or saved in the editor. Download them instead. Nodes with an older version of Halvo keep 4,194,304 bytes.`,
    },
    "files.pull_enabled": {
      label: t`Allow pulling files from a URL`,
      hint: t`When off, nobody can download a file from a URL into a server; nodes can also turn it off for themselves.`,
    },
    "integrations.paste.allow_private_network": {
      label: t`Allow a paste service on a private network`,
      hint: t`Needed for a paste service on this machine or in the local network. Leave it off for a public one.`,
    },
    "integrations.paste.enabled": {
      label: t`Allow uploads to a paste service`,
      hint: t`Lets an admin send a panel log or the diagnostics of a node to the paste service. Nothing is sent without a preview and a click.`,
    },
    "integrations.paste.preset": {
      label: t`Paste service`,
      hint: t`Custom uses the address below. Halvo ships no address of its own.`,
    },
    "integrations.paste.token": {
      label: t`Access token of the paste service`,
      hint: t`Leave it empty if the paste service needs none.`,
    },
    "integrations.paste.url": {
      label: t`Address of the paste service`,
      hint: t`HTTPS address that receives an upload and answers with a link to it.`,
    },
    "integrations.telemetry.allow_private_network": {
      label: t`Allow a telemetry target on a private network`,
      hint: t`Needed for a target on this machine or in the local network. Leave it off for a public one.`,
    },
    "integrations.telemetry.enabled": {
      label: t`Send telemetry`,
      hint: t`Once a day, at a random minute. Off until a root admin turns it on after seeing exactly what would be sent.`,
    },
    "integrations.telemetry.preset": {
      label: t`Telemetry target`,
      hint: t`Custom uses the address below. Halvo ships no address of its own.`,
    },
    "integrations.telemetry.url": {
      label: t`Address of the telemetry target`,
      hint: t`HTTPS address that receives the telemetry once a day.`,
    },
    "logs.retention_days": {
      label: t`Keep panel logs for (days)`,
      hint: t`Older daily log files are deleted.`,
    },
    "mail.mandrill_api_key": {
      label: t`Mandrill API key`,
      hint: t`From the Mandrill settings of your Mailchimp account.`,
    },
    "mail.postmark_token": {
      label: t`Postmark server token`,
      hint: t`From the API tokens of your server at Postmark, not the account token.`,
    },
    "mail.mailgun_api_key": {
      label: t`Mailgun API key`,
      hint: t`A sending key of the domain is enough.`,
    },
    "mail.mailgun_region": {
      label: t`Mailgun region`,
      hint: t`The region the domain was created in; the other one does not know it.`,
    },
    "mail.mailgun_domain": {
      label: t`Mailgun sending domain`,
      hint: t`As it is listed at Mailgun, for example mg.example.com. The sender address should belong to it.`,
    },
    "mail.transport": {
      label: t`Mail transport`,
      hint: t`How Halvo hands over its mails. The fields of a service count only while it is chosen here.`,
    },
    "mail.allow_private_network": {
      label: t`Allow a mail server on a private network`,
      hint: t`Needed for a relay on this machine or in the local network. Leave it off for a public mail provider.`,
    },
    "mail.encryption": {
      label: t`Encryption`,
      hint: t`STARTTLS usually uses port 587, TLS port 465. Certificates are always checked.`,
    },
    "mail.from_address": {
      label: t`Sender address`,
      hint: t`The address mails are sent from, for example noreply@example.com.`,
    },
    "mail.from_name": { label: t`Sender name` },
    "mail.host": {
      label: t`SMTP server`,
      hint: t`Host name or IP address. Leave it empty to send no mails.`,
    },
    "mail.notify.backup_finished": {
      label: t`Backup finished`,
      hint: t`Each user also chooses per server whether they get it for manual and scheduled backups.`,
    },
    "mail.notify.install_finished": { label: t`Install finished` },
    "mail.notify.password_changed": { label: t`Password changed` },
    "mail.notify.reinstall_finished": { label: t`Reinstall finished` },
    "mail.notify.restore_finished": { label: t`Restore finished` },
    "mail.notify.subuser_added": { label: t`Added as a subuser` },
    "mail.notify.subuser_removed": { label: t`Removed as a subuser` },
    "mail.notify.transfer_finished": {
      label: t`Server transfer finished`,
      hint: t`Sent to the server owner when a transfer to another node succeeds or fails.`,
    },
    "mail.password": { label: t`SMTP password` },
    "mail.port": { label: t`Port` },
    "mail.username": {
      label: t`SMTP user name`,
      hint: t`Leave it empty if the mail server needs no login.`,
    },
    "databases.prefer_local_hosts": {
      label: t`Prefer database hosts assigned to the node`,
      hint: t`A new database goes to a host assigned to the server's node, if one has room. When off, the host with the fewest databases is used.`,
    },
    "databases.client_creation_enabled": {
      label: t`Allow users to create databases`,
      hint: t`When off, only admins create databases. Existing ones stay and keep working.`,
    },
    "schedules.task_limit": {
      label: t`Maximum tasks per schedule`,
      hint: t`Schedules that already have more keep their tasks.`,
    },
    "security.edge": {
      label: t`Edge proxy`,
      hint: t`Choose Cloudflare only if every request reaches the panel through Cloudflare.`,
    },
    "security.trusted_proxies": {
      label: t`Trusted proxies`,
      hint: t`Comma-separated IP ranges (CIDR) of reverse proxies whose forwarded client address is used.`,
    },
    "servers.description_editable": {
      label: t`Users can edit server descriptions`,
      hint: t`When off, only admins can change a server's description.`,
    },
    "transfers.concurrency": {
      label: t`Concurrent transfers per node`,
      hint: t`How many server transfers may stream at the same time from or to one node. The rest wait.`,
    },
    "update.base_url": {
      label: t`Release download address`,
      hint: t`Where the panel looks for new signed releases. Updates install only from the address in the server's update configuration; the update check warns when the two differ.`,
    },
    "update.channel": {
      label: t`Update channel`,
      hint: t`Stable gets tested releases, beta gets them earlier. Panel and node updates use this channel. Every release is signed.`,
    },
    "webhooks.allow_private_network": {
      label: t`Allow global webhooks to private networks`,
      hint: t`Lets admin webhooks reach private and loopback addresses. Server webhooks never can.`,
    },
    "webhooks.retention_days": {
      label: t`Keep webhook deliveries for (days)`,
      hint: t`Older delivery log entries are deleted.`,
    },
  };
  return {
    text: (key: SettingKey): SettingText => texts[key],
    problem: (entry: CatalogEntry, problem: ValueProblem): string => {
      switch (problem) {
        case "int":
          return t`Enter a whole number from ${n(entry.min)} to ${n(entry.max)}.`;
        case "length":
          return t`Enter at most ${n(entry.maxLen)} characters.`;
        case "enum":
          return t`Choose one of the options.`;
        case "control":
          return t`Remove the control characters.`;
        case "email":
          return t`Enter an email address such as noreply@example.com.`;
        case "origins":
          return t`Enter at most ${n(entry.maxItems)} addresses such as https://shop.example.com, separated by commas and without a path.`;
      }
    },
    enumLabel: (key: SettingKey, value: string): string => {
      if (key === "auth.captcha") {
        switch (value) {
          case "off":
            return t`Off`;
          case "pow":
            return t`Proof of work (recommended, runs locally)`;
          case "turnstile":
            return t`Cloudflare Turnstile (sends visitor data to Cloudflare)`;
          case "recaptcha":
            return t`Google reCAPTCHA (sends visitor data to Google)`;
        }
      }
      if (key === "app.avatars.provider") {
        switch (value) {
          case "initials":
            return t`Initials (sends nothing)`;
          case "gravatar":
            return t`Gravatar (receives a hash of the email address)`;
          case "uiavatars":
            return t`UI Avatars (receives the initials)`;
        }
      }
      if (key === "mail.encryption") {
        switch (value) {
          case "none":
            return t`None (not encrypted)`;
          case "starttls":
            return t`STARTTLS`;
          case "tls":
            return t`TLS`;
        }
      }
      if (key === "mail.transport") {
        // Names of the services; never translated.
        const names: Record<string, string> = {
          smtp: "SMTP",
          mailgun: "Mailgun",
          mandrill: "Mandrill",
          postmark: "Postmark",
          sendmail: "sendmail",
          log: t`Panel log only (sends nothing)`,
        };
        return names[value] ?? value;
      }
      if (key === "mail.mailgun_region") {
        if (value === "us") return t`United States (us)`;
        if (value === "eu") return t`European Union (eu)`;
      }
      if (key === "app.units") {
        if (value === "binary") return t`Binary (MiB, GiB)`;
        if (value === "decimal") return t`Decimal (MB, GB)`;
      }
      if (key === "app.default_locale") return localeName(value);
      if (key === "update.channel") {
        if (value === "stable") return t`Stable`;
        if (value === "beta") return t`Beta`;
      }
      if (key === "app.default_navigation") {
        if (value === "sidebar") return t`Sidebar`;
        if (value === "top") return t`Top bar`;
      }
      if (key === "app.default_console_font") {
        switch (value) {
          case "system":
            return t`System monospace font`;
          case "jetbrains_mono":
            return "JetBrains Mono";
          case "fira_code":
            return "Fira Code";
          case "source_code_pro":
            return "Source Code Pro";
          case "ibm_plex_mono":
            return "IBM Plex Mono";
        }
      }
      if (key === "auth.password_login") {
        if (value === "enabled") return t`On`;
        if (value === "disabled") return t`Off (root admins with a second factor only)`;
      }
      if (key === "auth.mfa_required") {
        switch (value) {
          case "none":
            return t`Nobody`;
          case "admins":
            return t`Admins (root admins and role holders)`;
          case "all":
            return t`Every user`;
        }
      }
      if (key === "security.edge") {
        if (value === "none") return t`None or another proxy`;
        if (value === "cloudflare") return t`Cloudflare`;
      }
      return value;
    },
  };
}
