# Instance settings

The settings that hold for the whole panel are under **Settings** (**Einstellungen**) at the foot of the sidebar. Every setting has a default, so a new panel works without a visit to this page. This page explains each setting once, in the order of the user interface.

- To see the settings you need the permission `admin.settings.read`, to change them `admin.settings.manage`. The settings marked **root** can only be changed by a root admin who confirms their identity.
- A change applies at once and needs no restart, unless the text says otherwise. Every change is in the audit log.
- Each setting also has an environment variable. A value from there locks the field, which then shows **Set by the environment** (**Aus der Umgebung**). The [configuration reference](reference/config.md#instance-settings-set-from-the-environment) has the variable, type, default and range of each setting; [Configuration](configuration.md#instance-settings-from-the-environment) says how the variables work.

The names in `code` are the setting keys of the API (`GET` and `PATCH /api/application/settings`).

## General

| Setting | Meaning |
|---|---|
| **Panel name** (**Panel-Name**)<br>`app.name` | Shown in the browser title, in mails and on the sign-in page. |
| **Public panel URL** (**Öffentliche Panel-URL**), root<br>`app.public_url` | The `https` address of the panel. Node commands, mail links and passkeys use it. Set up DNS and TLS first: [TLS and domains](tls-and-domains.md#setting-the-domain). |
| **Default language** (**Standardsprache**)<br>`app.default_locale` | For visitors and new users until they choose a language. The page offers the 32 languages of the panel; all except English and German are marked as machine-translated. |
| **Debug logging** (**Debug-Protokollierung**)<br>`app.debug` | Writes more detail to the panel log. Answers of the panel do not change. The [health page](operations.md#health) reminds you while it is on. |

**Logo and favicon** (**Logo und Favicon**) are on the same page. The logo is a PNG or WebP file, the favicon a PNG file; the page shows the largest size it accepts. The panel stores every image again as PNG and refuses SVG. Without an own image it shows Halvo's.

## Updates

| Setting | Meaning |
|---|---|
| **Update channel** (**Update-Kanal**)<br>`update.channel` | **Stable** (**Stabil**) or **Beta**. Updates of the panel and the nodes use this channel. See [Updates and rollback](updates.md). |
| **Release download address** (**Download-Adresse für Releases**)<br>`update.base_url` | Where the panel looks for new releases. The field is for reference only: updates are installed from the address in `/etc/halvo/update.env` ([Configuration](configuration.md#the-update-helper)). |

## Appearance

These values hold for each user until they choose their own under **Account** (**Konto**).

| Setting | Meaning |
|---|---|
| **Units** (**Einheiten**)<br>`app.units` | Sizes in binary (MiB, GiB) or decimal units (MB, GB). |
| **Default navigation** (**Standard-Navigation**)<br>`app.default_navigation` | **Sidebar** (**Seitenleiste**) or **Top bar** (**Obere Leiste**). |
| **Default console font** (**Standard-Konsolenschrift**)<br>`app.default_console_font` | The monospace font of the system or one of four fonts that the panel brings along. |

## Sign-in

| Setting | Meaning |
|---|---|
| **Password login** (**Anmeldung mit Passwort**), root<br>`auth.password_login` | See [Signing in without passwords](accounts.md#signing-in-without-passwords). |
| **Require a second factor** (**Zweiten Faktor verlangen**), root<br>`auth.mfa_required` | See [Security hardening](security.md#two-factor-authentication-for-admins). |

The section **Sign-in protection** (**Anmeldeschutz**) has the [captcha](accounts.md#captcha): `auth.captcha`, `auth.captcha.pow_difficulty`, `auth.turnstile.site_key`, `auth.turnstile.secret_key`, `auth.recaptcha.site_key` and `auth.recaptcha.secret_key`, all root.

## Game servers

| Setting | Meaning |
|---|---|
| **Users can edit server descriptions** (**Benutzer können Serverbeschreibungen bearbeiten**)<br>`servers.description_editable` | When off, only admins change the description of a server. |
| **Allow pulling files from a URL** (**Herunterladen von Dateien über eine URL erlauben**)<br>`files.pull_enabled` | When off, no node downloads files from a URL into a server. What a node allows is set on its page: [Pulling files from a URL](nodes.md#pulling-files-from-a-url). |
| **Maximum file editor size (bytes)** (**Maximale Dateigröße im Editor (Byte)**)<br>`files.editor_max_bytes` | See [The size limit of the file editor](nodes.md#the-size-limit-of-the-file-editor). |
| **Maximum tasks per schedule** (**Maximale Aufgaben pro Zeitplan**)<br>`schedules.task_limit` | 1 to 10. A schedule that already has more keeps its tasks. |
| **Concurrent transfers per node** (**Gleichzeitige Übertragungen pro Knoten**)<br>`transfers.concurrency` | How many [transfers](servers.md#transfers) run at the same time from or to one node, 1 to 10. The others wait. |

## Databases

| Setting | Meaning |
|---|---|
| **Allow users to create databases** (**Benutzer dürfen Datenbanken anlegen**)<br>`databases.client_creation_enabled` | When off, only admins create databases. Existing ones stay and keep working. |
| **Prefer database hosts assigned to the node** (**Dem Knoten zugewiesene Datenbank-Hosts bevorzugen**)<br>`databases.prefer_local_hosts` | When on, a new database goes to a host that is assigned to the server's node, if it has room. When off, it goes to the host with the fewest databases. |

The hosts themselves are described under [Database hosts](servers.md#database-hosts).

## Proxies and client addresses

**Trusted proxies** (`security.trusted_proxies`) and **Edge proxy** (`security.edge`), both root, tell the panel which address belongs to a visitor. See [Security hardening](security.md#trusted-proxies).

## Backups

| Setting | Meaning |
|---|---|
| **Backups per server in the throttle window** (**Backups pro Server im Drosselungsfenster**)<br>`backups.throttle_limit` | How many backups one server can create within the window, default 2. The panel refuses more. |
| **Backup throttle window (seconds)** (**Zeitfenster der Backup-Drosselung (Sekunden)**)<br>`backups.throttle_period` | Default 600. 0 turns the limit off. |

How many backups a server may keep is a limit of the server, not of the instance ([Limits](servers.md#limits)).

## Logs, activity and webhooks

| Setting | Meaning |
|---|---|
| **Keep panel logs for (days)** (**Panel-Protokolle aufbewahren (Tage)**)<br>`logs.retention_days` | Older daily files of the [panel log](operations.md#panel-log) are deleted. Default 14. |
| **Keep activity for (days)** (**Aktivität aufbewahren (Tage)**)<br>`activity.retention_days` | Older entries of the activity and the audit log are deleted. Default 90. See [Security hardening](security.md#client-ip-addresses-and-account-privacy). |
| **Show admin actions in server activity** (**Admin-Aktionen in der Serveraktivität zeigen**)<br>`activity.show_admin_on_servers` | When on, the owner and the subusers also see what an admin did on their server. The audit log always has these actions. |
| **Keep webhook deliveries for (days)** (**Webhook-Zustellungen aufbewahren (Tage)**)<br>`webhooks.retention_days` | Older entries of the delivery log are deleted. Default 30. |
| **Allow global webhooks to private networks** (**Globale Webhooks in private Netzwerke erlauben**)<br>`webhooks.allow_private_network` | Lets the [webhooks of the instance](operations.md#webhooks) reach private and loopback addresses. Webhooks of a server never can. |

## API rate limits

Requests per minute. Further requests get `rate_limited` until the minute is over.

| Setting | Counted per |
|---|---|
| **Requests per minute in the browser** (**Anfragen pro Minute im Browser**)<br>`api.rate_limit.session` | signed-in user, default 600 |
| **Client API requests per minute** (**Anfragen pro Minute an die Client-API**)<br>`api.rate_limit.client` | account API key, default 240 |
| **Application API requests per minute** (**Anfragen pro Minute an die Anwendungs-API**)<br>`api.rate_limit.application` | application API key, default 600 |

## API compatibility

The card **API compatibility** (**API-Kompatibilität**) next to the rate limits decides whether tools made for Pterodactyl and Pelican can use this panel, whether their live console works and which web pages may call this API. [Tools made for Pterodactyl or Pelican](api-compat.md#settings) describes the three settings and the keys for such tools.

## Profile pictures

| Setting | Meaning |
|---|---|
| **Source of the pictures** (**Quelle der Bilder**), root<br>`app.avatars.provider` | The picture of a user who has not uploaded one. **Initials** (**Initialen**), the default, sends nothing to anyone. **Gravatar** gets a SHA-256 hash of the user's email address, **UI Avatars** the two initials and a color. |
| **Users can upload a profile picture** (**Benutzer können ein Profilbild hochladen**), root<br>`app.avatars.upload` | An uploaded picture stays on the panel and is used instead of the external service. When you turn this off, uploaded pictures are hidden, not deleted. |

With an external service the panel fetches the pictures, never the browser. The service sees the address of the panel and not that of a visitor.

## Mail

**Settings → Mail** (**Einstellungen → Mail**) decides how mails go out. Without it Halvo sends none: no password reset, no account setup and no notifications. All fields except the sender name are root settings.

Choose the **Mail transport** (**Versandweg**, `mail.transport`) first. The page then shows the fields that count for it.

| Transport | Fields | Note |
|---|---|---|
| SMTP (default) | **SMTP server** (`mail.host`), **Port** (`mail.port`), **Encryption** (**Verschlüsselung**, `mail.encryption`), **SMTP user name** (`mail.username`), **SMTP password** (`mail.password`) | STARTTLS usually uses port 587, TLS port 465. Certificates are always checked. Leave the user name empty if the server needs no login. Without encryption, mails, reset links and the password are readable on the way, so use that only for a relay on the same machine. |
| Mailgun | sending domain (`mail.mailgun_domain`), region (`mail.mailgun_region`), API key (`mail.mailgun_api_key`) | A sending key of the domain is enough. The region is the one the domain was created in, `us` or `eu`. |
| Postmark | server token (`mail.postmark_token`) | From the API tokens of the server at Postmark, not the account token. |
| Mandrill | API key (`mail.mandrill_api_key`) | From the Mandrill settings of the Mailchimp account. |
| sendmail | none | Needs `/usr/sbin/sendmail` on the system of the panel. The container image of Halvo does not have it. |
| Panel log only (**Nur ins Panel-Protokoll**) | none | Sends nothing. The panel only notes in its log that there was a mail. |

**Sender address** (**Absenderadresse**, `mail.from_address`) and **Sender name** (**Absendername**, `mail.from_name`) count for every transport. A mail server in a private network also needs **Allow a mail server on a private network** (**Mailserver in einem privaten Netzwerk erlauben**, `mail.allow_private_network`); see [Security hardening](security.md#more-hardening).

A mail service receives every mail in full: the address, the text and the links in it, for example to reset a password.

Stored passwords and keys are encrypted and never shown again. An empty field keeps the stored value.

### Test mail and delivery status

Save first, then send a mail with **Send test mail** (**Testmail senden**). It uses the saved settings and shows the answer of the server, which can take up to 15 seconds. **Delivery status** (**Zustellstatus**) shows whether the last mails went out and, if not, at which step they failed and what the server answered. After failures the panel waits before it tries again.

### Notification mails

You can turn off each of these mails for everyone: backup finished (`mail.notify.backup_finished`), install finished (`mail.notify.install_finished`), reinstall finished (`mail.notify.reinstall_finished`), restore finished (`mail.notify.restore_finished`), server transfer finished (`mail.notify.transfer_finished`), added as a subuser (`mail.notify.subuser_added`), removed as a subuser (`mail.notify.subuser_removed`) and password changed (`mail.notify.password_changed`). All are on by default. Test mails, account setup mails and password reset mails cannot be turned off.

For the backup mail, each user also chooses per server whether they get it for backups by hand and by schedule.

## Integrations

The page **Integrations** (**Integrationen**) has the sections **Paste service** (**Paste-Dienst**) and **Telemetry** (**Telemetrie**), all root. Both are off after the installation. See [Uploads and telemetry](integrations.md).

## Banners

A banner is a message above every page, for example about a planned maintenance. Add one under **Settings → Banners** (**Einstellungen → Banner**).

- It needs a text in English and one in German; users see the one of their language, and the English one in every other language. The page shows a preview.
- **Audience** (**Zielgruppe**): everyone who is signed in, or admins only.
- **Severity** (**Dringlichkeit**): information, warning or critical. Users can dismiss a banner unless it is critical.
- **Shown from** and **Shown until** (**Angezeigt ab**, **Angezeigt bis**) are optional and in your time zone.

## Removed settings

The two timeouts for the connection to a daemon no longer exist. They never had an effect, because the panel does not connect to a daemon: each daemon opens the connection to the panel itself. If `HALVO_DAEMON_CONNECT_TIMEOUT` or `HALVO_DAEMON_REQUEST_TIMEOUT` is still in `halvo.env`, the panel starts as before and its log names the variable. You can delete the line.
