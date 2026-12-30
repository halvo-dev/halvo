# Users, roles and sign-in

Accounts are under **Management → Users** (**Verwaltung → Benutzer**), roles under **Management → Roles** (**Rollen**), and the providers for "Sign in with …" under **Access → Sign-in providers** (**Zugriff → Anmeldeanbieter**). What users change themselves is in the [user guide](../user/account.md). For billing systems and scripts, see [API automation](api.md).

## Creating a user

Select **New user** (**Neuer Benutzer**) and enter a username and an email address. The username has 3 to 32 lowercase characters.

- Set a password now, or let Halvo send an account setup mail with a link. The mail needs a [mail server](settings.md#mail); without one, set a password.
- The first and last name, an external ID and up to 20 roles are optional.
- A new user is never a root admin. A root admin grants that later on the page of the user.

A user who has not finished the setup shows **Setup pending** (**Einrichtung ausstehend**). **Resend the setup mail** (**Einrichtungsmail erneut senden**) on the page of the user sends a new link.

## The page of a user

Select a user in the list. An admin can only change users who hold no right that the admin lacks. Some actions ask for your password or second factor again.

| Section | What you can do |
|---|---|
| **Account** (**Konto**) | Change the username, email address, names and external ID, mark the email address as confirmed (root admins only) and set a new password, which signs the user out everywhere. **Managed by another system** (**Von einem anderen System verwaltet**) stops the user from changing username and email address ([API automation](api.md#accounts-managed-by-another-system)). |
| **Language and time zone**, **Profile picture** (**Sprache und Zeitzone**, **Profilbild**) | Set the language and the time zone, or remove an uploaded picture. |
| **Roles** (**Rollen**) | Give up to 20 [roles](#roles). |
| **Password reset** (**Passwort zurücksetzen**) | Send the user a mail with a reset link. |
| **Second factors** (**Zweite Faktoren**) | Remove every second factor, for example after a lost phone. |
| **API and SSH keys** (**API- und SSH-Schlüssel**) | Show and delete the keys of the user. The audit log records that you looked. |
| **Linked accounts** (**Verknüpfte Konten**) | Unlink an account at a sign-in provider. The panel refuses it if this is the user's last way to sign in. |
| **Owned servers** (**Server im Besitz**) | Give one, several or all servers to another owner, or use **Suspend all servers** (**Alle Server sperren**) and **Unsuspend all servers** (**Alle Server entsperren**). Suspending works for all servers or for none: you need the right on every node, and there may be at most 1000 servers. |
| **Root admin** | Grant or remove root admin rights. Only a root admin can do this. |
| **Status and deletion** (**Status und Löschen**) | A suspended user cannot sign in or use API keys; their servers keep running. A user can only be deleted when they own no server. |

**Export data** (**Daten exportieren**) downloads what the panel stores about the user, at most five times per hour. [Security hardening](security.md#client-ip-addresses-and-account-privacy) says what the file contains and who may export it.

## Users from the command line

Run these on the panel host. They also help when nobody can sign in.

| Command | Effect |
|---|---|
| `sudo halvo user create --username NAME --email EMAIL` | Creates a user and reads the password from standard input. `--root-admin` makes a root admin. `--no-password` queues the account setup mail instead. |
| `sudo halvo user list` | Lists the users with ID, email address, root admin flag, state and roles. `--query` filters by the start of the username or email address (at least two characters), `--suspended` and `--root-admin` by state. |
| `sudo halvo user set-password EMAIL` | Sets a new password, read from standard input. |
| `sudo halvo user set-root EMAIL` | Makes a user a root admin; with `--off` before the address it takes the right away. The last active root admin cannot lose it. |
| `sudo halvo user disable-mfa EMAIL` | Removes every second factor and ends all sessions. |
| `sudo halvo user delete EMAIL` | Deletes a user who owns no server. |
| `sudo halvo auth recover USERNAME` | Removes the second factors and prints a one-time recovery link ([Security hardening](security.md#two-factor-authentication-for-admins)). |

## Roles

A role is a set of admin permissions. Create one with **New role** (**Neue Rolle**), choose for each area whether its holders may only see it or also change it, and give the role to users.

- **All nodes** (**Alle Knoten**) or **Only the chosen nodes** (**Nur die ausgewählten Knoten**): a role for chosen nodes counts only for these nodes and their servers, backups and databases. Permissions that concern the whole panel, for example its settings, need a role for all nodes.
- A role never makes its holders root admins. Settings marked as root and actions such as deleting a node stay with root admins.
- Changing the permissions or nodes of a role signs its holders out. You can only change a role if you hold every right of every holder yourself.
- The page of a role lists the technical keys, such as `admin.nodes.read`. The API and this guide use these names.

To require a second factor from everybody with a role, see [Security hardening](security.md#two-factor-authentication-for-admins).

## Sign-in providers

Users can sign in with an account they already have elsewhere. Only a root admin can add a provider.

1. Select **Access → Sign-in providers** and add a provider. **OpenID Connect** covers most services, for example Google, GitLab, Keycloak and Microsoft. Discord, GitHub, Bitbucket, Facebook, X and Steam have a kind of their own. The kind cannot change later.
2. Enter a name for the button on the sign-in page. For OpenID Connect, also enter the **Issuer**, exactly as in the tokens of the provider. The client ID and the client secret come from the application you register at the provider.
3. Leave **Show on the sign-in page** (**Auf der Anmeldeseite anzeigen**) off and save. The page now shows the redirect address of the panel.
4. Register that address at the provider, then turn **Show on the sign-in page** on.

Two options decide who can sign in. Without them, only users who linked the provider in their account settings can.

- **Create an account for new users** (**Für neue Personen ein Konto anlegen**): anybody the provider lets in gets an account. Turn it on only for a provider whose users you know.
- **Link by confirmed email address** (**Über die bestätigte E-Mail-Adresse verknüpfen**): links an existing account if both sides have confirmed the same address. This never happens for administrators.

Facebook, X and Steam do not tell the panel a confirmed email address, so both options are not available for them, and users have to link them in their account first. Bitbucket does; it counts the primary address of the account if Bitbucket has confirmed it.

For a provider in your own network, turn on **Allow private and loopback addresses** (**Private und Loopback-Adressen erlauben**) and, if it has its own certificate authority, paste its certificate. The issuer cannot change while accounts are linked. A provider cannot be deleted while it is the only way to sign in for one of its users. A panel can have up to 64 providers.

The panel sends nothing to a provider until a user clicks its button.

## Signing in without passwords

**Password login** (**Anmeldung mit Passwort**, `auth.password_login`) in **Settings → Sign-in** turns the password form off for everybody. Users then sign in with a passkey or a [sign-in provider](#sign-in-providers), so set these up first. Root admins with a second factor can still use their password, so that a broken provider does not lock you out.

The setting does not change SFTP. Users decide in their account whether SFTP accepts their password, and an admin can [allow only SSH keys on a node](nodes.md#sftp-limits-and-key-only-login).

## Captcha

A captcha slows down programs that try passwords or request mails. The panel asks for it before a sign-in with a password, a password reset mail and an account setup mail. Choose one under **Settings → Sign-in protection** (**Einstellungen → Anmeldeschutz**):

| Choice (`auth.captcha`) | How it works |
|---|---|
| `off` (default) | No captcha. The [login lockout](security.md#two-factor-authentication-for-admins) always works. |
| `pow` | The browser solves a small calculation. Nothing leaves the panel. The difficulty (`auth.captcha.pow_difficulty`) goes from 16 to 24, default 18. Each step doubles the work; from 22 on a phone can need minutes. |
| `turnstile` | Cloudflare Turnstile. Needs a site key and a secret key from Cloudflare. |
| `recaptcha` | Google reCAPTCHA v2, invisible. Needs a site key and a secret key from Google. |

Turnstile and reCAPTCHA load a script of the provider on the sign-in page and send it data about the visitor. Mention that in your privacy policy. Visitors whose browser blocks the script cannot sign in with a password.

After 30 wrong answers within 15 minutes, an address has to wait. Failures of the provider do not count. If a broken captcha keeps everybody out, set `HALVO_AUTH_CAPTCHA=off` in `halvo.env` and restart the service.
