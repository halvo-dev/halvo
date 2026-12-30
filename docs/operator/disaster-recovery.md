# Panel disaster recovery

This page rebuilds a lost panel host on a new machine from your own backups: the database, the master key, the configuration and certificates, and the link to the nodes. It covers the package installation (`install.sh`). Use it when the panel host is gone or must be rebuilt (disk lost, VM deleted, host compromised and reinstalled). It is not for:

- a failed panel update: [Updates and rollback](updates.md#rollback);
- lost or damaged game server files: [Restore drills](backups.md#restore-drills);
- a lost node: install the node again and restore its servers from backups.

The nodes keep running while the panel is away. Game servers that run stay up; nothing can be started, stopped or changed until the panel is back.

## The recovery kit

Keep these off the panel host, encrypted, and readable only by the people who may rebuild the panel. Each is a secret.

| Item | Made with | Why you need it |
|---|---|---|
| Database dump `halvo-DATE.dump` | `pg_dump -Fc` (below, and [The panel database](backups.md#the-panel-database)) | users, servers, nodes and their keys, settings, backup records |
| Master key `halvo-master.key` | `halvo master-key export` ([Master key](backups.md#master-key)), once: the key never changes | decrypts the secrets in the dump. Without it the panel refuses to start on the restored database |
| Configuration bundle `halvo-config-DATE.tar.gz` | `tar` (below) | `halvo.env`, `update.env`, the panel's certificates and ACME account, backup gateway configurations. Nodes pin a self-signed panel certificate; with the original one they reconnect without any change |
| The Halvo version `halvo-version.txt` | `dpkg-query` (below) | the replacement installs the same version, never an older one |
| Recovery words (24 words) | `halvo recovery init` ([Recovery words](backups.md#recovery-words)) | not needed for this procedure; they are the fallback when the dump or the master key is lost ([Without a dump or without the master key](#without-a-dump-or-without-the-master-key)) |

The database logins and their passwords (`/etc/halvo/credentials/database-url`, `database-owner-url`) are not part of the kit. The replacement's installer creates the same logins with new passwords. The other roles (`halvo_activity_owner`, `halvo_maintenance`) come from `halvo migrate`, which the installer runs.

### Building the kit

Run these on the working panel host and copy the files off the host over an encrypted channel. Repeat the dump, the bundle and the version on every schedule you back up the database (for example daily); export the master key once.

```sh
sudo install -d -m 0700 /var/backups/halvo
sudo sh -c 'umask 077; runuser -u postgres -- pg_dump -Fc halvo > /var/backups/halvo/halvo-$(date +%F).dump'
sudo sh -c 'umask 077; tar -C / --ignore-failed-read -czf /var/backups/halvo/halvo-config-$(date +%F).tar.gz etc/halvo/halvo.env etc/halvo/update.env etc/halvo/backup-gateways var/lib/halvo/tls var/lib/halvo/acme'
sudo sh -c 'umask 077; dpkg-query -W -f="\${Version}\n" halvo > /var/backups/halvo/halvo-version.txt'
sudo halvo master-key export --out /root/halvo-master.key
```

`--ignore-failed-read` keeps `tar` going when a path does not exist (no backup gateway, no ACME certificate); it still prints a warning for each. The bundle holds the TLS private keys: keep it `0600` like the dump.

Check that the dump is readable before you rely on it:

```sh
sudo sh -c 'runuser -u postgres -- pg_restore --list < /var/backups/halvo/halvo-YYYY-MM-DD.dump' | grep -E 'Archive created|dbname|TOC Entries'
```

A readable dump prints its date, `dbname: halvo` and the number of entries (about a thousand on a small panel):

```text
; Archive created at 2026-12-16 12:36:11 UTC
;     dbname: halvo
;     TOC Entries: 1057
```

Keep the certificate fingerprint with the kit; step 5 compares it: `sudo openssl x509 -in /var/lib/halvo/tls/self-signed.crt -noout -fingerprint -sha256` (a panel with only an ACME or your own certificate has no `self-signed.crt`).

## Before you start

- **Same address.** The replacement must answer at the panel's public URL (`app.public_url`). For a domain, point its DNS record to the new host. For a bare IP address the new host needs that address; otherwise every node has to be re-pointed ([Changing the public URL safely](tls-and-domains.md#changing-the-public-url-safely-spec-0012-d58)).
- **Same or newer version.** Install the version from `halvo-version.txt`. A newer version works too: `halvo migrate` upgrades the restored schema. An older one refuses the database (`schema_too_new`).
- **A supported, empty host** with the same ports open as before ([Firewall ports](security.md#firewall-ports)). Do not open the setup wizard on it.
- **Stop the old host for good** if it still runs (for example after a compromise). Two panels with the same database and key must never run at once.

## Restore on the replacement host

The examples use the kit in `/root/halvo-restore` and the dump date `YYYY-MM-DD`.

### 1. Copy the kit and put the master key in place

```sh
sudo install -d -m 0700 /root/halvo-restore
# copy the four files into /root/halvo-restore, then:
sudo install -d -m 0755 /etc/halvo
sudo install -d -m 0700 /etc/halvo/credentials
sudo install -m 0600 -o root -g root /root/halvo-restore/halvo-master.key /etc/halvo/credentials/master.key
```

The package never replaces an existing master key, so the installer uses this one instead of creating a new one.

### 2. Install the same version

```sh
HALVO_VERSION="$(sudo cat /root/halvo-restore/halvo-version.txt | tr '~' '-')"
case "$HALVO_VERSION" in *-*) HALVO_CHANNEL=beta ;; *) HALVO_CHANNEL=stable ;; esac
curl -fsSL "https://get.halvo.dev/releases/$HALVO_VERSION/install.sh" | sudo bash -s -- --channel "$HALVO_CHANNEL" --version "$HALVO_VERSION" --public-url https://panel.example.com
```

This runs the installer of exactly that release. The Debian package writes a prerelease as `1.0.0~beta.1`, the release is called `1.0.0-beta.1`, and prereleases are published in the `beta` channel; the first two lines take care of both.

Pass the same options as for the original installation: `--public-url` only if you used it then, and the same `--https-port`, `--http-port` and `--acme-email`. The installer creates the logins `halvo_owner` and `halvo` with new passwords (`Database login halvo_owner ready`, `Database login halvo ready`), an empty database, runs `halvo migrate` and starts the panel. It prints a setup URL, a setup code and a new certificate fingerprint for the empty database: ignore all three, and do not open the wizard.

### 3. Replace the database with the dump

Open a root shell with `sudo -i` and run all of this in it:

```sh
systemctl stop halvo.service
# an empty database, owned by the owner login
runuser -u postgres -- dropdb halvo
runuser -u postgres -- createdb -O halvo_owner halvo
# the dump, restored by the owner login; port and password come from its credential file
URL_FILE=/etc/halvo/credentials/database-owner-url
export PGHOST=127.0.0.1 PGUSER=halvo_owner PGDATABASE=halvo
export PGPORT="$(sed -nE 's|^.*@[^/]*:([0-9]+)/.*|\1|p' "$URL_FILE")"
export PGPASSWORD="$(sed -nE 's|^[a-z]+://[^:/@]*:([0-9a-f]+)@.*|\1|p' "$URL_FILE")"
runuser -u postgres -- psql -X -c 'GRANT halvo_activity_owner TO halvo_owner WITH INHERIT TRUE, SET TRUE'
runuser -u postgres -- pg_restore --exit-on-error --single-transaction -d halvo < /root/halvo-restore/halvo-YYYY-MM-DD.dump
runuser -u postgres -- psql -X -c 'REVOKE halvo_activity_owner FROM halvo_owner'
unset PGHOST PGUSER PGDATABASE PGPORT PGPASSWORD
halvo migrate
```

Then leave the root shell with `exit`.

`pg_restore` reads the dump from standard input, so the file can stay `0600 root`. It connects as `halvo_owner`, not as a superuser: a dump holds functions and commands that PostgreSQL runs during the restore, and this way they get no more rights than that login has. Every object keeps its original owner and grants; the roles exist since step 2. `halvo_owner` takes the role `halvo_activity_owner` only for the restore, and gives it up itself: run as `postgres`, the `REVOKE` would take away its right to grant the role, and later updates would fail.

A successful `pg_restore` prints nothing. With `--single-transaction` a failed one leaves the database empty rather than half restored: run the `REVOKE` and the `unset` anyway, fix the cause and repeat everything from `dropdb`. `halvo migrate` applies the migrations of a newer release, if any, and logs `migrate done`.

### 4. Restore the configuration and certificates

```sh
sudo rm -rf /var/lib/halvo/tls /var/lib/halvo/acme
sudo tar -C / -xpzf /root/halvo-restore/halvo-config-YYYY-MM-DD.tar.gz
sudo ls -la /etc/halvo/halvo.env /etc/halvo/update.env /var/lib/halvo/tls
```

The installer's panel created a new self-signed certificate in step 2; the first command removes it so the original one (the one the nodes pinned) comes back. Run as root, `tar` restores the owners by name, also when the `halvo` user has another numeric ID on the new host: `halvo.env` is `0640 root:halvo`, `update.env` `0600 root:root`, `/var/lib/halvo/tls` `0700 halvo:halvo`.

### 5. Start the panel and check it

```sh
sudo systemctl start halvo.service
sudo journalctl -u halvo.service -n 20 --no-pager
sudo halvo doctor
```

The journal must show `automatic TLS on` with the original fingerprint in `self_signed_sha256` (for a self-signed panel) and `panel listening` with the original `public_url`. Until the nodes have reconnected, a `backups.infrastructure` job may log `Job errored; retrying` with `backup_target_unavailable` for a node-local target; it stops once the node is back.

A panel with the wrong key does not start: the service keeps restarting (`systemctl is-active halvo.service` prints `activating`) and every attempt logs `keys: the master key does not match the encrypted data in the database`. Stop it, put the right file in `/etc/halvo/credentials/master.key` (`0600 root`) and start it again. Never let it run with a new key; it cannot read the stored secrets.

`halvo doctor` exits 1 when it shows warnings; that is normal here. `migrations` must be `ok` with the same schema as on the old host, and `database` and `database_logins` `ok`. For a self-signed panel, `self_signed` shows the same `sha256` as the fingerprint you kept with the kit, and `openssl x509 -in /var/lib/halvo/tls/self-signed.crt -noout -fingerprint -sha256` prints it too.

## Reconnect the nodes

Nodes connect to the panel on their own and retry while it is away. A node reconnects without any change when all three hold:

1. its panel URL reaches the replacement (DNS or address, see [Before you start](#before-you-start));
2. the panel serves the certificate the node trusts: the restored self-signed certificate for a pinned node, or any publicly trusted certificate for a node enrolled without `--fingerprint`;
3. the node's key in the restored database is its current one, that is, the node was not re-enrolled after the dump was taken.

```sh
sudo halvo node list
```

A node retries at most every 30 seconds, so every node must show `online` within a minute or two; the node logs `panel link connected`. A node that finds the database older than what it knows also logs `the panel was restored from an older database; events and revocations go on from there`, and the open file, SFTP and console sessions on it end, and links for one upload or download that were not used yet stop working; users open them again. The line is missing when the node had not connected and nothing on it had changed since the dump. If only events of backups were lost, the line says so, and no session ends.

After that line the node no longer relies on the settings that it has for its servers. Each server asks the panel once, at its next start, restart, installation, update or backup, and then runs with the settings of the restored database (limits, ports, variables, suspension). A server that is running keeps its settings until then; one that is suspended in the restored database is stopped at once. After a crash while the panel is away, the server starts again with the settings that the node has, and asks at the next start.

The settings of the node itself, such as SFTP read-only and the memory reserve, are those of the restored database as soon as the node is connected again. Until then it keeps the ones it has.

A node with `halvod` 1.0.0-beta.1 does not do this: **Start** can keep the settings from after the dump. Use **Restart** once for each of its servers, also after an update of `halvod`. If a start fails with `server_suspended` although the server is not suspended, update `halvod` on the node and re-enroll it (below), or suspend and unsuspend the server until it starts.

For a node that stays offline, read its log on the node (`sudo journalctl -u halvod -n 50`):

| The node logs | Cause | Fix |
|---|---|---|
| `panel link disconnected` with `connection refused` or a timeout | the URL does not reach the new host | DNS, address, firewall port 443 |
| the old and the new certificate fingerprint with a re-pin command | the panel serves another certificate than the node pinned (for example the bundle was not restored) | restore `/var/lib/halvo/tls` from the bundle (step 4), or re-pin the node ([Nodes and a self-signed panel certificate](tls-and-domains.md#nodes-and-a-self-signed-panel-certificate)) |
| `panel link failed permanently` with `unauthenticated: node authentication failed` | the node was re-enrolled after the dump; the restored database holds its previous key | re-enroll it with a new token (below) |
| `panel link disconnected` with `event sequence gap`, again and again | the node runs `halvod` 1.0.0-beta.1, which cannot go on with a restored database | update `halvod` on the node, or re-enroll the node (below) |
| `halvod stopped` with `epoch moved backwards` | the node runs `halvod` 1.0.0-beta.1 and was enrolled more than once after the dump; the restored panel counts the enrollments from there | update `halvod` on the node, and it starts with the enrollment it has; or re-enroll it again until it starts, every time raises the number by one |
| `halvod stopped` with `invalid_argument: invalid message`, again and again | the node runs `halvod` 1.0.0-beta.1, and the clock of the panel host was ahead before the restore, so the settings of the node look newer than those of the panel | check the clock of the panel host, then update `halvod` on the node; a new enrollment does not help |
| `halvod stopped` with `node.json and node.key are from an earlier enrollment` | these two files are older than the state of the node, for example from a backup; nothing was changed | put the current files back, or re-enroll the node (below). If these are the current files, `halvod` has run with older ones in between that it did not know ([Data directory](nodes.md#data-directory)), and only a new enrollment helps |

Re-enrolling a node keeps its servers and their files:

```sh
# on the panel host: a new one-time token for the node (ID from halvo node list)
sudo halvo node token NODE_ID
# on the node: paste the enrollment_token value into a root-only file, then
sudo sh -c 'umask 077; cat > /root/halvo-token'
sudo halvod enroll --force --panel https://panel.example.com --fingerprint <sha256> --token-file /root/halvo-token
sudo systemctl restart halvod
sudo shred -u /root/halvo-token
```

`halvo node token` prints `enrollment_token:`, `expires_at:` (one hour) and a ready `command:` line. `halvod enroll --force` prints nothing when it succeeds. The still-running daemon then logs `panel link failed permanently` once, because its old key is no longer valid; after the restart it logs `panel link connected`. One new enrollment is enough, however often the node was enrolled before. Until the node has the revocations of the panel, it lets nobody into files, SFTP and consoles. Leave out `--fingerprint` for a panel with a publicly trusted certificate ([Nodes and a self-signed panel certificate](tls-and-domains.md#nodes-and-a-self-signed-panel-certificate)).

## Verify the restored panel

Do all of these before you tell users the panel is back:

1. `sudo halvo doctor` prints `overall: ok`, or `overall: warning` (exit 1) with only warnings you already had before the loss.
2. `sudo halvo node list` shows every node `online`.
3. `sudo halvo setup code` refuses with `setup: setup is already complete` (exit 1); the restored instance does not offer the wizard.
4. Sign in with an existing admin account (password and second factor). Sessions from before the dump are still valid until they expire; new sign-ins work like before.
5. Stop and start one server from the shell, then check its console in the browser. This proves the node accepts the restored panel's commands. The node ID is in `halvo node list`, the server ID in the server's address in the browser (`/servers/<server ID>`):

   ```sh
   sudo halvo server power --node NODE_ID --action stop SERVER_ID
   sudo halvo server power --node NODE_ID --action start SERVER_ID
   ```

   Each prints `SERVER_ID  queued  cmd_…`; the flags come before the server IDs.
6. Open **Servers & games → Backups** and restore one recent backup into a test server ([Drill 1](backups.md#drill-1-restore-in-the-panel)). The node can open the repository only with the password the panel decrypted with the master key, so a working restore proves the key and the dump belong together.
7. **System → Settings → Mail**: send a **Test mail** (the SMTP password is one of the encrypted secrets).

## What a restore does not bring back

Everything after the dump is lost to the panel:

- **Servers created after the dump** still exist on their node, but the panel does not know them. `halvod doctor` lists their containers under `orphan_containers`; Halvo never touches them. Copy what you need out of their directories, then remove them.
- **Backups taken after the dump** stay in their repositories, but the panel has no record of them and does not list or delete them. The recovery words still open them offline ([Drill 2](backups.md#drill-2-offline-recovery-without-the-panel)).
- **Users, settings and other changes after the dump** are gone; make them again. Begin with those that took access away: a password that was changed after the dump is the old one again, and a subuser who was removed has access again. Access to a node that was already open can last up to 10 minutes after that. If that matters, stop `halvod` on the node for a good 10 minutes (`sudo systemctl stop halvod`); its servers go on meanwhile.
- **Settings of a node** that were changed after the dump are those of the dump again, also where the node has newer ones. An older version of the panel does not know every setting. The node uses the default for each one it does not know, for example for the limits of backup exports and remote pulls and for the MTU of the server network.
- **Activity and audit entries after the dump** are gone.
- **Telemetry** is off on the replacement, also when it was on in the dump; a root admin turns it on again if you want it ([Uploads and telemetry](integrations.md#telemetry)).

## Without a dump or without the master key

The panel cannot be restored without both. What stays recoverable:

- **Game server data:** the recovery words open every backup repository without the panel ([Drill 2](backups.md#drill-2-offline-recovery-without-the-panel)).
- **Settings, roles, eggs, schedules and the user list:** the newest [panel profile](backups.md#panel-profile) in each backup target, readable with the recovery words. v1 cannot import it; it shows you what to set up again.

Install a new panel, complete the wizard, enroll the nodes again (`halvod enroll --force` with a token from the new panel) and restore each server from its backups. The new panel cannot use the old backup records; recover the files offline with the recovery words and upload them into new servers.

## Practise it

Run this procedure once on a scratch host before you need it, and again after a major update: the dump, the key and the bundle from the live panel, a test machine that answers at a test URL (`--public-url` of the test machine), and the checks above. Keep nodes out of the test (a node reconnects to whichever panel answers at its URL); without nodes, checks 1, 3, 4 and 7 still prove the kit is complete.
