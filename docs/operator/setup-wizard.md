# Setup wizard

After `install.sh` (or `halvo setup code` in Compose) the rest of the setup happens in the browser. No configuration file is edited by hand (AGENTS.md §7).

## Setup code

The installer prints three things to the terminal, never to a log:

- the **setup URL** (`https://<public URL>/setup`; it never contains the code),
- the **setup code** (12 characters, valid 24 hours, stored only as a hash),
- without a domain, the **SHA-256 fingerprint** of the panel's self-signed certificate. Compare it with the one the browser shows before you accept the certificate.

A lost or expired code is replaced with `halvo setup code --regenerate` (run it as shown in [Configuration](configuration.md#running-halvo-commands-from-a-shell)); it revokes the old code and its sessions.

Wrong codes are limited to 5 attempts per address per 15 minutes; after 20 failures from all addresses within 15 minutes every attempt waits 2 seconds. There is no lockout, so nobody can block your setup by guessing (S-09). Setup endpoints answer only over TLS and refuse with `setup_not_initialized` until `halvo setup code` has run.

## Steps

The wizard is resumable: closing the browser keeps every finished step. Each step is checked by the server and runs once; a finished step answers `setup_step_done`.

The step names below are the wizard's labels, with the German label in parentheses. Optional steps have **Skip for now** (**Vorerst überspringen**).

| # | Step | Required | What happens |
|---|---|---|---|
| 1 | **Setup code** (**Einrichtungscode**) | yes | The code opens a setup session (2 hours). |
| 2 | **Language** (**Sprache**) | yes | The instance's default language (setting `app.default_locale`). The step lists the 32 languages of the panel; all except English and German are marked as machine-translated. |
| 3 | **Name and address** (**Name und Adresse**) | yes | **Name of this panel** (`app.name`) and, optionally, **Domain (optional)**. With a domain the panel requests an ACME certificate and the wizard moves to `https://<domain>`; the session travels with a one-time token in the URL fragment (`#token=…`, 60 seconds, single use). See [TLS and domains](tls-and-domains.md). |
| 4 | **Admin account** (**Admin-Konto**) | yes | **Username**, **Email address** and password of the first root admin (**Create the admin account**), then the normal sign-in. When `auth.mfa_required` covers admins, the second factor (TOTP, or a passkey on a real domain) is enrolled right here. Otherwise enroll one later under **Security and sign-in** in the user menu; admins without a second factor see a permanent warning there ([Security](security.md#two-factor-authentication-for-admins)). |
| 5 | **Mail server** (**Mailserver**) | no | **Open the mail settings** leads to **Settings → Mail**: enter the SMTP server there and send a **Test mail**. The step shows the **Delivery status**; confirm with **The mail server is set up** (**Der Mailserver ist eingerichtet**). Without a mail server, Halvo sends no mail (password resets, notifications); `halvo doctor` warns. |
| 6 | **Recovery words** (**Wiederherstellungswörter**) | no | The wizard shows the command `halvo recovery init`; run it on the panel host. It prints 24 words **once on the terminal**, asks for three of them back and stores only a public key. The words never cross HTTP. The wizard waits until the key exists and asks you to confirm that the words are stored offline. Skipping leaves a notification and a warning on the **Health** page until the words exist. See [Backups and recovery](backups.md#recovery-words). |
| 7 | **Master key backup** (**Backup des Hauptschlüssels**) | no | `halvo master-key export --out /root/halvo-master.key` writes the panel's master key (`0600`, never logged). Store the file offline and delete it from the server. You confirm it in the wizard. |
| 8 | **Backup target** (**Backup-Ziel**) | no | **Open the backup targets** leads to **Backups → Targets**, where you add a target ([Backups](backups.md#backup-targets)); confirm with **A backup target is set up** (**Ein Backup-Ziel ist eingerichtet**). |
| 9 | **This server as a node** (**Dieser Server als Knoten**) | no | Creates a node for the panel host (name and `https://<panel host>:8443` suggested from the instance settings) and shows its install command with `--local`. Run it in a terminal; the browser never gets root. The wizard waits until the node has connected before you can continue. |
| 10 | **Eggs** | no | Paper, Velocity and Vanilla ship with Halvo and are preselected under **Eggs included with Halvo**: **Preview the selected eggs** (**Vorschau der ausgewählten Eggs anzeigen**) runs each through the normal import preview, **Import 3 eggs** (**3 Eggs importieren**; the number follows the selection) saves the ones without errors. They need no egg index, so this works offline. An egg whose name is already installed is not offered again. Twelve more eggs are already there without an import ([Eggs that come with Halvo](eggs.md#eggs-that-come-with-halvo)). More eggs come from the signed egg index below, each with its own preview. |

On the last page, **Finish** (**Abschluss**), **Finish the setup** (**Einrichtung abschließen**) ends the setup: the code, every setup session and every handover token are revoked, and every setup endpoint answers 404 `setup_completed` from then on.

Run the commands of steps 6, 7 and 9 as root on the panel host. As root, `halvo` finds the database URL and the master key in `/etc/halvo/credentials` by itself ([Running halvo commands from a shell](configuration.md#running-halvo-commands-from-a-shell)):

```sh
sudo halvo recovery init
sudo halvo master-key export --out /root/halvo-master.key
```

`halvo recovery init` refuses without a terminal unless `--accept-risk` is given (for scripts).

## After the wizard

- Add nodes ([Installation](install.md#node)) and check them with `halvod doctor` ([Doctor output](doctor.md)).
- Open **Settings** ([Instance settings](settings.md)) for the settings the wizard did not cover; every setting there has a default.
- Read [Security hardening](security.md) before you give the panel to other users.
