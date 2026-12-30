# Updates and rollback

Halvo updates itself from **signed** releases (ADR-0024). Every client checks the minisign signatures against the release keys built into the binary, a signed channel index that expires after at most 30 days, and refuses downgrades. An admin always starts an update; nothing updates unattended. Update the panel first, then the nodes.

## Update information

Updates are managed on the **Updates** page in the sidebar's **System** group. The panel fetches the channel index once a day and when an admin selects **Check for updates now** (**Jetzt nach Updates suchen**). Admins with `admin.updates.read` see the available version, its changelog under **What is new** (**Was ist neu**) and the preflight result under **Checks before the update** (**Prüfungen vor dem Update**). They also get a notice above every page, **Halvo {version} is available.** (**Halvo {version} ist verfügbar.**). The source is the root-only setting `update.base_url` (`HALVO_UPDATE_BASE_URL`, default `https://get.halvo.dev`), the channel is `update.channel` (`stable` or `beta`). The default host redirects to the GitHub Release assets of `halvo-dev/halvo` (ADR-0041). Panel, update helper and `halvod` follow at most three https redirects, only to `github.com`, `objects.githubusercontent.com` and `release-assets.githubusercontent.com`; a firewall that limits outbound traffic must allow these and `get.halvo.dev` on port 443. Whatever host serves the files, everything is verified with the release keys built into Halvo.

If the index has expired, the page says **The update information is outdated, so no update can be installed.** (**Die Update-Informationen sind veraltet, daher kann kein Update installiert werden.**, code `update_index_expired`) and offers no update; `halvo doctor` warns (`channel_index`). A build without release keys shows **This build has no release keys** (**Diesem Build fehlen die Release-Schlüssel**, `release_keys_missing`) and never updates.

Self-update is off when `HALVO_SELF_UPDATE=disabled` is in `halvo.env` (the notice stays) and in the Compose image (`HALVO_DEPLOYMENT=compose`). A node has its own switch: pass `--self-update disabled` to `node.sh` on install or re-run ([Nodes](nodes.md#adding-a-node)). It writes `HALVOD_SELF_UPDATE=disabled` into `/etc/halvo/halvod.env`, stops pre-staging and makes the daemon refuse node updates from the panel with `feature_unavailable`; update its packages by hand then. The equivalent daemon flag is `halvod run --self-update disabled`. The panel's switch does not reach the nodes, so set both where you want no self-update at all.

### Moving from beta or RC to stable

The first stable release is published to `stable`. On a prerelease panel,
change **Update channel** to **Stable** in Settings, then select **Check for
updates now**. Start the update once the stable version appears on the
**Updates** page, then update the nodes. For a fresh prerelease installation
or a same-version repair, see [Install a prerelease](install.md#install-a-prerelease)
and [Re-running the script](install.md#re-running-the-script).

## Pre-staging

Halvo downloads a new release before anyone starts an update, so the update itself only installs it. Nothing is installed ahead of time, and every package is verified again right before it is used.

- **Panel**: when the index check finds a release newer than the installed panel, the panel writes `stage.json` (only the version and the channel, like `request.json`) to `/var/lib/halvo/update-requests/`. `halvo-update.path` starts the root helper, which fetches and verifies the index and the manifest itself, caches the installed version's package (the rollback package) and downloads the new package into its root-only cache (`/var/lib/halvo-update/private/cache/`), checking size and SHA-256 on that copy. It does not touch the database, the maintenance marker or the service. When nothing newer is available, the panel removes `stage.json`.
- **Nodes**: each daemon checks its own `--release-url` two minutes after it starts and then every 6 hours (plus up to 30 minutes of jitter) for the newest release of the channel of its last update (`stable` before the first one). A newer release is downloaded and verified into `/var/lib/halvod/cache/` together with the installed version's package. A node with `HALVOD_SELF_UPDATE=disabled` does none of this: it neither checks nor downloads.
- **Disk**: at most one pre-staged release is kept; an older one is removed. Nothing is downloaded while less than twice the package plus 512 MiB is free on that file system.
- **Use**: an update fetches and verifies the index and the manifest as before. If the cached package matches that freshly verified manifest (size and SHA-256), it is moved into the staging directory and verified there once more, exactly like a download; otherwise it is deleted and the package is downloaded. While the package is fetched and verified, the run is in the step **Checks, download and verification** (**Prüfung, Download und Signaturprüfung**, panel) or **Download the release** (**Release herunterladen**, node), and the update page shows an indeterminate progress bar with **The package is being downloaded and its signature checked. A package that was already downloaded in the background only needs a few seconds.** The bar has no percentage, because update runs report no byte counts.
- **Update during a pre-stage (panel)**: the helper looks for an update request every quarter second while it pre-stages. A request for the release it is downloading starts the run at once and continues with that download; a request for another release stops the pre-stage, and the update starts right away.

## Panel update (package install)

An admin with `admin.updates.manage` starts the update on the **Updates** page with **Update the panel to {version}** (**Panel auf {version} aktualisieren**) and confirms **Start the update** (**Update starten**) in the dialog (sudo mode). The panel itself cannot install packages: it only writes the requested version and channel to `/var/lib/halvo/update-requests/request.json`. A root unit (`halvo-update.path` → `halvo-update.service`) then runs the **installed** `/usr/bin/halvo update apply`, which re-fetches and re-verifies everything itself and reads only its own `/etc/halvo/update.env`.

The helper journals every step:

1. **Preflight**: an artifact for this OS and architecture exists, the installed version is at least the release's `min_upgrade_from`, free disk ≥ 2 × package size + database size, the `pg_dump` major version is at least the server's, no other run. A failure answers `update_preflight_failed` with the reason and changes nothing.
2. **Maintenance mode on** (below).
3. **Database dump**: `pg_dump -Fc` as `postgres`; the last three dumps are kept.
4. The installed package is kept for a rollback; the verified new package is installed (`/etc/halvo/halvo.env` and the credentials are never touched).
5. `halvo migrate` as the `halvo` user, then the service restarts.
6. **Health**: `/health/live` and `/health` must answer 200 within 120 seconds (`HALVO_UPDATE_HEALTH_TIMEOUT` in `update.env`); the helper asks every half second. The helper accepts only the panel's own certificate on that endpoint, compared byte for byte with the certificates it reads as root (see [Health certificate pin](#health-certificate-pin)).
7. Maintenance mode off. The panel answers again and can be used. The run is still `running`, but the update page already shows it as **Updated, being watched** (**Aktualisiert, wird überwacht**), and the panel card says **Panel updated, being watched** (**Panel aktualisiert, wird überwacht**).
8. **Stability watch** (step `check`, shown as **Stability watch (about 30 seconds)**): for 30 seconds `halvo.service` must stay active on the same main process without a restart, and `/health/live` may not fail three times in a row. Then the run is `succeeded` (**Updated, stable**). What a failure does is described under [A failed stability watch](#a-failed-stability-watch).

The state is in `/var/lib/halvo-update/` (`root 0755`): `public/` holds `state.json` and the maintenance marker (readable by the panel), `private/` (`0700`) holds the staging copy, the kept package, the dumps and the journal. **Latest updates** (**Letzte Updates**) on the update page lists every run, also after a rollback; a run opens with its **Steps** (**Schritte**) and, after a failure, the **Output of the failing step** (**Ausgabe des fehlgeschlagenen Schritts**).

### Health certificate pin

The health step talks to the panel over loopback HTTPS and trusts exactly the leaf certificate the panel serves: it must equal one of the certificates in `HALVO_UPDATE_HEALTH_CERTS` in `/etc/halvo/update.env` (comma-separated absolute files or directories; a directory contributes its `*.crt` files). Another program that took over the panel's port during the restart gets no health token and fails the step. The default is `/var/lib/halvo/tls,/var/lib/halvo/acme`, the panel's self-signed directory and ACME cache.

The helper reads only `update.env`, never `halvo.env` (SPEC-0012 D29/D42). If the panel serves certificates from other places (`HALVO_TLS_CERT_FILE`, `HALVO_TLS_DIR` or `HALVO_ACME_DIR` in `halvo.env`), the installer writes the matching `HALVO_UPDATE_HEALTH_CERTS` line when it creates `update.env`, and prints the line to add when it keeps an existing `update.env`. When you change these TLS settings by hand later, set the key too, for example:

```sh
HALVO_UPDATE_HEALTH_CERTS=/etc/letsencrypt/live/panel.example.com/fullchain.pem,/var/lib/halvo/tls,/var/lib/halvo/acme
```

Without it every update fails its health step and rolls back. The failed step's output then names `HALVO_UPDATE_HEALTH_CERTS` and the locations it searched.

### Run states

Panel and node runs use the same labels:

| Run state | Label (English) | Label (German) | Meaning |
|---|---|---|---|
| `requested` | **Waiting to start** | **Wartet auf den Start** | The request is written; the root helper or the daemon has not picked it up yet. |
| `running` | **Running** | **Läuft** | Preflight, download, install, migrations, restart or health check. |
| `running`, step `check` | **Updated, being watched** | **Aktualisiert, wird überwacht** | The new version is installed and answers; the 30-second stability watch runs in the background. |
| `succeeded` | **Updated, stable** | **Aktualisiert, stabil** | The watch passed. |
| `failed` | **Failed, nothing changed** | **Fehlgeschlagen, nichts geändert** | A preflight check failed before anything was installed. |
| `rolled_back` | **Rolled back** | **Zurückgesetzt** | A step after the package swap failed; the previous version runs again. |
| `rollback_failed` | **Rollback failed** | **Rücksetzung fehlgeschlagen** | The rollback failed too (the run reached step `rollback`); see [Rollback](#rollback). |
| `rollback_failed`, step `check` (panel) | **Update held: needs your decision** | **Update angehalten: Ihre Entscheidung ist nötig** | A failed stability watch was not rolled back to keep the data written since; see [A failed stability watch](#a-failed-stability-watch). |

### Maintenance mode

While an update runs, the panel answers 503 `maintenance` with `Retry-After` to every request except the health endpoints, static assets, sign-in, and the sessions of users with `admin.updates.manage` (never API keys), so admins can follow the update. Nodes keep running their servers and reconnect after the restart.

This is the panel's maintenance mode. A node's maintenance mode, which an admin switches per node, is described in [Nodes](nodes.md#node-maintenance-mode).

### Rollback

Any failure after the package swap up to the health check rolls back by itself: the service stops, the previous package (re-verified against its signed manifest) is reinstalled, the service restarts and must pass the health check; the run ends `rolled_back` with the failing step and its (redacted) output. Migrations are expand-only, so the database normally stays as it is; it is restored from the run's dump only when a migration failed partway or the previous version refuses the schema.

By hand, as root on the panel host:

```sh
sudo halvo update rollback                     # roll the last run back to the previous package
sudo halvo update rollback --restore-database  # also restore the run's dump: drops every change since the update
sudo halvo update resolve                      # mark a rollback_failed run as resolved after a manual repair
```

With `--restore-database` the panel is older than its nodes. The nodes go on with it by themselves, except those with `halvod` 1.0.0-beta.1: they can stay without a connection until you update `halvod` or enroll the node again ([Reconnect the nodes](disaster-recovery.md#reconnect-the-nodes)). Access that you took away since the update is back; take it away again first ([What a restore does not bring back](disaster-recovery.md#what-a-restore-does-not-bring-back)).

If the automatic rollback itself fails, the run is `rollback_failed`: maintenance mode **stays on**, and the update page and `halvo doctor` (check `update`) show the failed run. The commands for a repair by hand, with the names of this install, are at the end of the helper's log: `sudo journalctl -u halvo-update.service` (`halvo update rollback` prints them in your terminal). Run them in a root shell; the last one is `halvo update resolve`.

### Back to a release without reCAPTCHA

1.0.0-beta.1 and 1.0.0-beta.2 know neither reCAPTCHA nor profile pictures. If you use one of them and go back to such a release:

- **Before the rollback**, look into `halvo.env` (with Compose: the environment of the panel). Change `HALVO_AUTH_CAPTCHA=recaptcha` to `HALVO_AUTH_CAPTCHA=pow` and remove the lines that start with `HALVO_AUTH_RECAPTCHA_` or `HALVO_APP_AVATARS_`. The older release does not start with a value or a key it does not know, so the rollback would fail its health check.
- **After the rollback**, check the captcha under **System → Settings**. The older release refuses the newer database schema, so this rollback restores the dump and with it the settings from before the update. If the captcha was off then, it is off again, also when you selected reCAPTCHA or proof of work in the meantime. Choose **Proof of work** (**Proof of Work**) if you want one.

### A failed stability watch

During the stability watch maintenance mode is already off: admins, users and nodes may have changed data (servers, backups, sessions, the activity log). Halvo never throws those changes away by itself, so a failed watch, or a helper that was stopped during the watch, ends in one of two ways:

- **The update did not change the database schema** (no new migration): the rollback runs as above, but the database is not touched. The previous version runs again on the same data, every change is kept, and the run is `rolled_back` with the failed step `check`.
- **The update changed the schema, or its schema version cannot be read**: the previous version refuses a newer schema; if the version cannot be read, Halvo cannot rule out needing a restore. A rollback could therefore need to restore the dump written before the update and would drop every change made since maintenance mode went off. Halvo does **not** roll back. The new version stays installed, nothing is restored, maintenance mode goes **on** again (no further changes while you decide; admins with `admin.updates.manage` can still sign in), and the run is `rollback_failed` at step `check` (it never reaches step `rollback`) with a detail line starting with `not rolled back`. No new update starts, and `halvo doctor` (check `update`) reports Failed (exit 2): the update is held after the health check and the panel stays in maintenance until you decide, with both commands below. The update page shows such a run as **Update held: needs your decision** in a warning tone, with both commands to copy, and the admin banner says the same on every page. The helper's journal (`journalctl -u halvo-update.service`) prints both ways out:

```sh
sudo halvo update resolve                      # keep the new version: check `journalctl -u halvo.service` first; ends maintenance mode
sudo halvo update rollback --restore-database  # go back: restores the pre-update dump and drops every change made since the update started
```

The second command also concerns the nodes and the access that you took away since the update; see [Rollback](#rollback). `halvo update rollback` without `--restore-database` refuses here and names the dump's age. If the new version keeps crashing, look at `journalctl -u halvo.service` before you decide; a release with a fix can be installed after `halvo update resolve`.

A version older than the installed one is installed only through `halvo update rollback`; `install.sh` never downgrades.

## Node updates

Admins start node updates on the **Updates** page under **Node updates** (**Knoten-Updates**): tick one or more nodes, choose **Update the chosen nodes to {version}** (**Ausgewählte Knoten auf {version} aktualisieren**) and confirm **Update the nodes** (**Knoten aktualisieren**). One request takes up to 100 nodes and updates at most 3 at a time. Each node row shows the daemon and protocol version, its compatibility and its last run. The panel sends only the version; each daemon fetches the release from its own `--release-url` (`HALVOD_RELEASE_URL`, the panel never supplies a URL), verifies it and picks the package for its distribution and architecture (`update_unsupported_platform` if there is none).

A transient unit (`halvod-update-<run>`) runs a copy of the **currently installed** `halvod`, which keeps the old package, installs the new one and restarts the daemon. Game server containers keep running. The new daemon must reconnect to the panel within 5 minutes and pass `halvod doctor --quick` (enrollment, Docker, cgroups) right away; from then on it is ready and the run shows **Updated, being watched**. It must then stay connected and running for 30 seconds (no crash, no restart, no lost connection) and pass `halvod doctor --quick` once more; otherwise the old package is reinstalled and the daemon restarted. The state is in `/var/lib/halvod/update-state.json`.

A daemon from before resumable backup downloads does not know the directory `exports/` in the backups directory (`/var/lib/halvod/backups/exports` by default): after a rollback to such a version its files stay and count against the space of the node's own backups. Delete the contents of `exports/` then; they are only temporary copies for downloads, and a newer daemon cleans the directory itself when it starts.

### How long an update takes

With a pre-staged package, the part you wait for is only the apply step. The figures below come from one update of the test VPS from 0.91.17 to 0.91.20 on 2026-12-01 (fresh-VM harness timeline, a single run, not an average). That build still waited for a running pre-stage before it started the update and for the nodes' connections when the old panel stopped; both waits are gone since (see the panel notes below), and the panel column has not been measured on the VPS again yet.

| | Panel (pre-staged package) | Node (package downloaded during the update) |
|---|---|---|
| Request until the work starts | about 30 s until the root helper starts | not measured separately |
| Fetch, verification, install, migrations | 2.7 s after the helper started (re-verification 0.2 s) | 7 s (download 5 s, verification and `dpkg -i` 2 s) |
| Restart until healthy | 10 s | under 2 s (reconnect, then `halvod doctor --quick`) |
| Usable again (**Updated, being watched**) | 43.9 s after the request, 13.3 s after the helper started | 8.7 s after the update started |
| Run finished (**Updated, stable**) | 1 min 14 s after the request | 39 s after the request |

- **Panel**: the helper re-verifies the cached package, writes the database dump, installs the package, runs the migrations and restarts the service; once `/health` answers, maintenance mode goes off and the panel is usable. In the measured run most of the wait lay before the helper started (about 30 s: the request waited for the pre-stage download) and in the restart (about 10 s: the old panel waited for the nodes' connections). Now a request joins or stops a running pre-stage at once, and on the restart the old panel closes the nodes' connections at once; the nodes reconnect to the new panel within a few seconds, and open browser pages carry on with their next request. In the nested test VM these two steps went from about 30 s to 2.7 s and from 10 s to under 0.1 s. Slow migrations make the update longer; the run's steps show where the time goes. The 30-second stability watch follows while the panel is already usable.
- **Node**: index and manifest are verified, the cached package is re-verified (or downloaded), `dpkg -i` installs it and the daemon restarts and reconnects. The run moves through `fetch`, `verify`, `stage`, `install`, `restart` and `check`; it reaches `check` when the new daemon has reconnected (**Updated, being watched**), and about 30 seconds later it is `succeeded` (**Updated, stable**). During `restart` the node is briefly shown as disconnected; its servers keep running (Paper kept running in the measured run).

Without a pre-staged package the download comes first: about 40 MB, a few seconds on a fast link (5 s in the measured node update).

The 5 minutes are only the limit for the reconnect. A node that does not come back takes those 5 minutes before the rollback starts, so such an update ends after about 5 to 6 minutes as `rolled_back`, with the failing step and its output. A daemon that reconnects but fails the doctor is rolled back within seconds; one that crashes during the watch is rolled back as soon as that is seen.

- If a data directory of a node is behind a symlink, [check the links](configuration.md#check-the-links-before-an-update) before the first update from 1.0.0-beta.1: newer versions refuse links that another user could change.
- The panel refuses to update a node to a release whose contract is newer than the panel's own (`update_panel_first`): update the panel first.
- Nodes with an older NodeLink version that the panel still accepts (v1.10 or newer) keep working; the update page shows them as **Previous version, still supported** (**Vorherige Version, weiter unterstützt**) ([Nodes](nodes.md#node-versions)). Older ones show **Outdated** (**Veraltet**), are refused and show the `node.sh` command to re-run.

### A node with self-update turned off

A node with `HALVOD_SELF_UPDATE=disabled` refuses every node update from the panel (`feature_unavailable`, nothing is changed). The panel learns this switch only from such a refused run, so the first update you start on that node ends at once without touching it. From then on the node shows **Self-update turned off on this node** (**Selbst-Update auf diesem Knoten ausgeschaltet**): on the **Updates** page its row says **Self-update off** (**Selbst-Update aus**) and its box cannot be ticked, the node's page shows the same notice, and its card in the node list a short line. Each links here.

Update such a node by hand: run the node install script on the node again with the options you installed it with ([Install](install.md#node)). It installs the daemon of the current release and keeps the servers and the enrollment.

To let the panel update the node again, re-run `node.sh` with `--panel URL --self-update enabled`; it updates `/etc/halvo/halvod.env` and always restarts the daemon when the option is explicit. This also installs the channel's current halvod; add `--version <installed>` (for example `--panel URL --self-update enabled --version 1.2.3`) to keep the installed version. You can also set `HALVOD_SELF_UPDATE=enabled` (or remove the line) in that file and restart the daemon (`sudo systemctl restart halvod`). On the **Updates** page choose **Offer the update again** (**Update wieder anbieten**) in the node's row; its box can be ticked until the next run. If the node still refuses, the state comes back.

### Back to a version without NodeLink v1.13

1.0.0-beta.1 and 1.0.0-beta.2 do not speak NodeLink v1.13. After a rollback to one of them the containers of the servers go on running, whichever side went back.

**Only the panel goes back.** The nodes can stay on the newer `halvod`: it notices that the panel is older, logs `the panel speaks an older NodeLink version than this daemon` and leaves out what that panel does not know.

- The older panel refuses the newer database schema, so the rollback restores the dump of the update. Servers, settings and backups made since then are lost to the panel; [What a restore does not bring back](disaster-recovery.md#what-a-restore-does-not-bring-back) says what becomes of them on the nodes.
- A server whose settings were changed after the dump keeps its running container and gets the settings of the dump at its next start.
- `halvod` keeps its own settings from the newer panel, for example its listeners and the time zone. The older panel neither shows nor changes them.
- If the newer panel had moved the port for files and console, the older panel still gives browsers the former one. `halvod` closes that 10 minutes after the move, or when it restarts, and then files and console of the node do not open. Set `HALVOD_LISTEN` in `/etc/halvo/halvod.env` to the port of the older panel, for example `HALVOD_LISTEN=:8443`, and run `systemctl restart halvod`. After the next update of the panel, remove the line and restart `halvod` again.
- **SFTP with SSH keys only** (**SFTP nur mit SSH-Schlüsseln**) is off again if you turned it on after the dump, so SFTP takes passwords. Turn it on in the older panel; a node on the newer `halvod` applies it.
- After the next update of the panel, the node uses its own values again, because the dump has no settings for `halvod`. Set them in the panel once more.
- The other settings of a node, among them the limits for exports and remote pulls and the MTU of the server network, can be newer on the node than in the dump. [What a restore does not bring back](disaster-recovery.md#what-a-restore-does-not-bring-back) says which ones apply then.
- The older panel can show such a node as **Outdated** (**Veraltet**), although its `halvod` is newer. It works all the same.

**A node goes back.** An update that fails and rolls back by itself needs no preparation, because the node had none of the new features before. If you install an older `halvod` by hand, prepare the node while the newer one still runs:

1. Stop the servers of the node that use shell mode, the host's network or a custom network. The older `halvod` cannot stop or kill them: both fail with `runtime_failed`, and the server runs on until the node is updated again.
2. Remove `HALVOD_ALLOW_HOST_NETWORK`, `HALVOD_CUSTOM_NETWORK` and `HALVOD_ALLOW_DATA_MOUNT_TARGETS` from `/etc/halvo/halvod.env`. The older `halvod` does not start with a key it does not know; the servers run on, but the panel cannot reach the node.

The panel keeps every setting. While the node is older:

| On the older node | What happens |
|---|---|
| Servers without a newer feature | nothing changes: they start, stop and restart as before |
| A server whose egg uses shell mode, an installer with a writable root file system, the image's own stop signal, SIGABRT or SIGKILL, a config file named by a variable, a config edit with a pattern or of a list element, or the Hytale sign-in | it does not start, install or move there: 503 `feature_unavailable` |
| A server on the host's network or a custom network | it does not start: 503 `feature_unavailable`. Other servers of the node cannot change to these modes: 422 `network_mode_unavailable` |
| A mount with a target outside `/mnt/` | it is left out, and the server starts without it |
| Lock window after crashes, lines of the crash excerpt, time zone and autostart of a server; settings of `halvod`, exports and remote pulls; MTU of the server network | the panel does not send them; it refuses a new value with 503 `feature_unavailable` and accepts the default |
| **SFTP with SSH keys only** (**SFTP nur mit SSH-Schlüsseln**), the two SFTP limits and the upload limit of the node | **Warning:** the older `halvod` does not know them. It asks for passwords again and passes them on to the panel, which refuses every one while the setting is on; SSH keys work. SFTP has the default limits again, and only the disk limit of the server bounds an upload |
| A schedule step that deletes files, Docker's disk usage, the image cleanup, a diagnostics bundle, a link token for an installer | refused with `feature_unavailable` |
| The download of a backup | it cannot be resumed; an interrupted one starts from the beginning |

After the next update of the node all of it works again, also for the servers that ran on in the meantime.

## Docker Compose

The Compose panel never updates itself; the update page shows the command. Read the digest of the new image and check with `cosign verify` that the image has the signature of the release workflow ([the command](../release.md#verify-an-image)). Then pin the digest in `.env` and update:

```sh
docker buildx imagetools inspect <registry>/halvo-panel:<new version>     # prints "Digest: sha256:…"
# .env: HALVO_IMAGE=<registry>/halvo-panel:<new version>@sha256:<digest>
docker compose pull && docker compose up -d
```

Every start runs `halvo migrate --backup-dir /var/lib/halvo/backups/db`, which writes a `pg_dump -Fc` (`halvo-<schema version>-<time>.dump`) before migrating and refuses a database whose schema is newer than the image (`schema_too_new`), so an older image never runs on a newer schema.

After a successful start, `migrate` keeps the newest 10 dumps and removes older ones. The newest dump of each of the last three older schema versions stays in any case, so the one a rollback needs is still there after many starts. That makes at most 13 dumps; a full copy of the database each, so plan the disk space. When the dump or the migration fails, nothing is removed, and files with other names are never touched: copy a dump you want to keep to another name or place. The image versions up to 1.0.0-beta.2 remove nothing.

### `migrate` fails with `pg_dump failed`

With the panel image 1.0.0-beta.1, every `docker compose up -d` after the first one stops at the `migrate` service. Its log (`docker compose logs migrate`) ends with `migrate: pg_dump failed` and `events_id_seq` or `permission denied for table events_p…`: the login that writes the dump may not read the activity log. No data is lost; the panel only does not start. Let the login read it, once, and start again:

```sh
docker compose exec postgres psql -U postgres -d halvo -c "GRANT pg_read_all_data TO halvo_owner WITH INHERIT TRUE"
docker compose up -d
```

`halvo_owner` is the login of `migrate` only; the panel does not use it. The grant can stay, also for later updates.

### Roll back

Going back to 1.0.0-beta.1 or 1.0.0-beta.2 needs a look at the captcha first: [Back to a release without reCAPTCHA](#back-to-a-release-without-recaptcha).

To roll back, set the previous `HALVO_IMAGE` and run `docker compose up -d`; that is usually enough because migrations are expand-only. If `migrate` refuses with `schema_too_new`, or the update broke the data, restore the dump the failed update wrote, as shown step by step in [`deploy/compose/README.md`](../../deploy/compose/README.md#rollback).
