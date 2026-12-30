# Backups and recovery

Halvo backs up game servers with **restic** (ADR-0013): one encrypted, deduplicated repository per server. The panel generates and holds each repository's password. A second restic key per repository can be opened only with the instance's **recovery words** (ADR-0023), so backups stay readable when the panel and its database are lost. Only the panel deletes snapshots, and only snapshots it knows.

Three secrets matter:

| Secret | Where it lives | What it protects | Keep a copy |
|---|---|---|---|
| Recovery words (24 words) | nowhere on the server; printed once | every backup repository, without the panel | offline, on paper or in a password manager |
| Master key | `/etc/halvo/credentials/master.key` (Compose: `./secrets/master.key`) | the secrets in the panel database (repository passwords, SMTP password, tokens) | offline, exported with `halvo master-key export` |
| Panel database | PostgreSQL on the panel host | users, servers, settings, backup records | regular `pg_dump` (below) |

To rebuild a lost panel host from these, see [Panel disaster recovery](disaster-recovery.md).

## Backup targets

Admins choose where backups go under **Backups → Targets** (**Ziele**) with **Add a target** (**Ziel hinzufügen**); the wizard's **Backup target** step links there. Each server's repository lives in one target.

| Kind | Where | Protection against a compromised node |
|---|---|---|
| `node_local` | on the node, `/var/lib/halvod/backups` (`HALVOD_BACKUPS_DIR`) | none: whoever controls the node can delete them; use it for quick restores, not as the only copy |
| `gateway_disk` | a directory served by `rest-server --append-only` | the node can add but not delete or overwrite |
| `gateway_s3` | an S3 bucket behind `rclone serve restic --append-only` | the same; the S3 credentials stay with the gateway |

For gateway targets the nodes never write to storage directly. They go through an append-only gateway and the Halvo gateway proxy (`halvo backup-gateway-proxy`), which terminates TLS, accepts only the restic layout of the one repository a credential belongs to, and enforces the storage budget before a byte is stored (ADR-0022). The panel writes the gateway's credential and budget files (`/var/lib/halvo/backup-gateways/<target_id>/`, `0600`). It never calls `systemctl`: it queues a request in `/var/lib/halvo/gateway-spool/`, and the root helper `halvo backup-gateway-helper` (`halvo-gateway.path`) starts, restarts or reloads the units `halvo-backup-gateway@<target_id>` (the upstream: `rest-server` or `rclone`) and `halvo-backup-gateway-proxy@<target_id>` for targets the panel database knows (SPEC-0012 D55). Both run as user `halvo` with `ProtectSystem=strict`. The package installs them; nothing needs enabling, the panel starts each target's units on its next sync.

**Disk roots.** A `gateway_disk` root must lie below `/srv/halvo-backups/` or `/var/lib/halvo/backup-targets/` (SPEC-0012 D57); the panel refuses any other root, and two targets never share or nest their roots. Both bases are `0755 root:root`; every directory between a base and a root must be root-owned and not writable by others. The root itself is created by the helper on the first start (`halvo:halvo 0700`), so you do not create it. To keep backups on another disk, mount it at `/srv/halvo-backups` (root-owned, `0755`) before you create the target, for example with this `/etc/fstab` line:

```text
/dev/disk/by-label/backups  /srv/halvo-backups  ext4  defaults,nofail  0  2
```

**Proxy configuration.** Each gateway target needs a proxy configuration you write once, `/etc/halvo/backup-gateways/<target_id>/proxy.json` (`0640 root:halvo`, the directory `0750 root:halvo`). It names the address the nodes reach (the target's `gateway_url`), the TLS certificate whose CA you enter as `gateway_ca_pem`, the upstream socket and the files the panel writes:

```json
{
  "target_id": "<target_id>",
  "listen": ":8443",
  "tls_cert": "/etc/halvo/backup-gateways/<target_id>/cert.pem",
  "tls_key": "/etc/halvo/backup-gateways/<target_id>/key.pem",
  "network": "unix",
  "upstream": "/run/halvo-backup-gateway/<target_id>/upstream.sock",
  "budgets_file": "/var/lib/halvo/backup-gateways/<target_id>/budgets.json",
  "htpasswd_file": "/var/lib/halvo/backup-gateways/<target_id>/htpasswd",
  "state_file": "/var/lib/halvo/backup-gateway-state/<target_id>.json"
}
```

The key must be readable by `halvo` (`0640 root:halvo`). Open the `listen` port to the nodes only. `node_local` targets need none of this. A target's `max_bytes` and `min_free_bytes` bound what it accepts.

Unknown files that appear in a repository are never deleted automatically; **Backups → Suspicious data** (**Verdächtige Daten**) lists them for a decision, and the **Backups** section of a node's page links to that node's entries (**Suspicious data of this node**).

### Free space for backups on the node

A backup into a `node_local` target must not use up the free space that the node keeps for itself (`--disk-reserve`, default 1 GiB). `halvod` measures the server first and refuses the backup if that does not fit in front of the reserve. A running server can still grow afterwards, so `halvod` looks at the free space every 250 milliseconds while the backup runs. When less than the reserve is free, for whatever reason, the backup ends with `disk_reserve_exceeded`. What it had written is removed, and the older backups stay as they are. Free some space on the node or choose another target, then start the backup again.

What is written between two looks still goes into the reserve, so keep `--disk-reserve` larger than what your disk can write in a second.

### A damaged snapshot

A snapshot file in the repository can get damaged, for example by a disk fault. The other backups stay restorable, but until the damaged snapshot is gone the repository frees no space, because every cleanup (prune) fails, and new backups to it can fail too. The panel log then has a line with `"code":"snapshot_damaged"`, the IDs of the snapshots and, where the panel knows them, of their backups:

```sh
sudo journalctl -u halvo | grep snapshot_damaged
```

1. Check the storage first. If the target was only unreachable or the disk returns errors, repair that; the snapshot may be readable again.
2. Delete the backup named in `backup_ids` as usual. If the line names no backup, open **Backups → Suspicious data** and delete the entry with this snapshot ID.
3. The next cleanup frees the space; after an entry under **Suspicious data** it starts at once. Nothing else in the repository changes.

For backups on a node's own disk, update the daemon of that node as well as the panel. An older daemon reports the deletion as done but leaves the damaged file, and it cannot list the repository. After the update, a snapshot whose backup was already deleted that way appears under **Suspicious data**.

A snapshot file of less than 16 bytes makes restic crash. Halvo lists, names and deletes such a file like any other damaged one, and the backup gateway refuses to store one.

Halvo removes the damaged file only when somebody deletes that backup or entry (a rotation counts too). Two reads have to show that its content does not match its name, or that it does match while restic still cannot use it, or crashes on it, although it opens the repository with its key. If a read fails, or the storage refuses the removal, for example because of an object lock, the deletion fails and is tried again. The backup then stays in the list and is marked as **Deletion failed, retrying**. If a rotation chose it, it no longer counts towards the backup limit, and the next scheduled backup rotates the next one.

## Backup settings of a node

The section **Backups** in the settings of a node decides for its servers:

- **Backup target of this node** (**Backup-Ziel dieses Knotens**): the target for new repositories, or the default of the instance. Existing backups stay where they are and can still be restored.
- **Space for backups on the node** (**Platz für Backups auf dem Knoten**): counts for a `node_local` target. 0 means half of the file system with the backups.
- **Upload limit** and **Download limit** (**Upload-Limit**, **Download-Limit**): the bandwidth for backups and for restores and downloads. 0 means no limit.

The section **Backup downloads** (**Backup-Downloads**) below it is about the archives that a node prepares for downloads, see [SHA-256 of a backup archive](#sha-256-of-a-backup-archive).

How often a server may create a backup is an [instance setting](settings.md#backups), and how many it may keep is a [limit of the server](servers.md#limits). A server can start at most two restores within ten minutes.

## What a backup leaves out

A backup contains all files of the server but the ones that an ignore file in the server's root excludes. Halvo looks for these names, in this order:

1. `.halvoignore`
2. `.pelicanignore`
3. `.pteroignore`

Only the first one that exists counts, even if it is empty. The others have no effect then and their patterns are not merged, so a server that comes from Pelican or Pterodactyl keeps its exclusions until it gets a `.halvoignore`. Patterns that are entered with the backup itself apply in addition.

The file has one pattern per line, as in `.gitignore`: `#` starts a comment, `!` includes a file again, and a pattern with a `/` in it counts from the server's root. It has at most 1000 lines and 64 KiB, and a pattern at most 512 bytes. If a line is not valid, the backup fails with `backup_ignore_invalid`.

The first name that exists must be a regular file. If it is a directory, a symbolic link, a file with a second hard link or a file larger than 64 KiB, the backup fails with `backup_failed` and saves nothing. Halvo does not go on to the next name, because the backup would then contain other files than you expect. Rename or delete the entry, or put a regular file in its place, and start the backup again.

## SHA-256 of a backup archive

A download of a backup gets the SHA-256 of its archive once a node has built the archive as a file. By default the first download starts that. If you set **Prepare the archive and its SHA-256** (**Archiv und SHA-256 vorbereiten**) to **Right after every backup** (**Direkt nach jedem Backup**) in the section **Backup downloads** (**Backup-Downloads**) of the node's settings, the node builds it right after every successful backup, so the SHA-256 is known before anybody downloads. This reads the whole backup once more.

- A node builds one such archive at a time, and only while nobody downloads from it and no deletion, restore, check or prune waits for the repository.
- Everything that needs the repository for itself goes first and stops a running build: a deletion, also the one that makes room for the next scheduled backup, a restore from a node-local target, a transfer of the server, a new repository credential or recovery key. A restore waits a few seconds for the end of the build; deleting all backups, starting a transfer or changing the credential answers that the repository or the server is busy once, and works on the next try. Checks and prunes wait for the build instead.
- The panel tries a backup up to three times; after that the SHA-256 comes with the first download.
- A download that a user starts while the node builds an archive for the same server is streamed: it works, but it cannot be resumed after an interruption, and it has no SHA-256.
- **Space for prepared archives** (**Platz für vorbereitete Archive**) in the same section limits what they take on the disk. Empty means 100 GiB or 20 % of the file system with the backups, whichever is smaller. With 0 the node builds no archives at all, and every download is streamed. Once you have saved a number you can change it, but not empty the field again.
- Both settings need a daemon with protocol version 1.13. For an older one the section shows them read-only and says that the node needs an update.

## Recovery words

Create them once, on the panel host, during the wizard or later:

```sh
sudo halvo recovery init
```

- It prints 24 words once, on the terminal, and asks for three of them back. Only a public key and its fingerprint are stored. The words never cross HTTP and never reach a log.
- Without a terminal it refuses unless you pass `--accept-risk`.
- From then on every new repository gets a recovery key. Repositories created before (for example when the wizard step was skipped) have no recovery key yet and get it from a job; **Backups → Recovery** (**Wiederherstellung**) shows how many are still missing under **Repositories without a recovery key** (**Repositorys ohne Wiederherstellungsschlüssel**). Until `recovery init` has run, admins get the notification **No recovery words are set up for encrypted backups.** and the **Health** check **Backup recovery key** (**Wiederherstellungsschlüssel für Backups**) warns.
- In each target, Halvo writes a small **recovery file** per repository, `.halvo-recovery/<repository_id>.<fingerprint>.json` below the target's root (or prefix), which holds the repository's recovery password encrypted to the public key. The fingerprint names the recovery key, so old and new files coexist during a rotation.

`halvo recovery rotate` creates new words and a new key. A job adds the new key and recovery file to every repository and removes the old ones only after the new ones are verified; **Backups → Recovery** shows the progress per repository under **Rotation of the recovery words** (**Erneuerung der Wiederherstellungswörter**). Run a restore drill (below) with the new words right after a rotation.

## Panel profile

From v1 on, the panel also writes an encrypted **panel profile** to every backup target: `.halvo-profile/<instance_id>.<UTC time>.json` below the target's root (or prefix). It is encrypted to the same recovery public key as the recovery files, so only the 24 recovery words open it.

- **What it holds:** settings that are not secret, roles, eggs, schedules with their tasks, and users (ID, username, email, root admin flag, roles).
- **What it never holds:** password hashes, MFA secrets and recovery codes, sessions, API keys, node tokens, target credentials, secret settings (such as the mail password), server variable values, recovery files or any other secret.
- **When:** at most once per target every 10 minutes after a change, and at least once a day. On `node_local` targets the node writes it into its backups directory on behalf of the panel. Each target keeps the newest 30 files plus the oldest; only the panel deletes them.
- **Without recovery words** nothing is written; the **Backup recovery key** check already warns.
- **Failures** never block a change. The panel retries with a growing delay (up to one hour), and the **Health** check **Backup gateway** warns while a target's last attempt failed.
- **Older nodes:** a node whose daemon is older than the panel's profile commands gets no profile until you update it. The **Backup gateway** check warns about it; nothing fails or retries meanwhile.

The panel cannot import a profile. You can read one offline, on any machine with `halvo`:

```sh
halvo recover --profile /srv/restore/.halvo-profile/<instance_id>.<time>.json > profile.json
# type the 24 words on standard input
```

It prints the profile as JSON. A profile written by a newer Halvo is refused with "needs a newer Halvo".

## Master key

```sh
sudo halvo master-key export --out /root/halvo-master.key
```

The file is created `0600` and must not exist yet; the key is never logged. Move it offline and delete it from the server. Without the master key, a restored panel database cannot decrypt its stored secrets; the recovery words still open the backups.

## The panel database

Server backups do not contain the panel database. Back it up on your own schedule, for example daily. The dump is sensitive (password hashes, the encrypted secrets, email addresses, sessions): create it `0600` in a directory only root can read, never with the default umask:

```sh
sudo install -d -m 0700 /var/backups/halvo
sudo sh -c 'umask 077; runuser -u postgres -- pg_dump -Fc halvo > /var/backups/halvo/halvo-$(date +%F).dump'
```

The root shell opens the file with umask `077`, so it is `0600 root`; `pg_dump` itself runs as `postgres`. Copy the dumps off the host over an encrypted channel and keep them `0600` there too. The update helper also keeps a dump of the last three updates (see [Updates](updates.md)), which is no replacement.

The panel keeps the technical records of its backup work (the commands it sent to the nodes and their locks on the repositories) for 90 days after the work ended; backups, restores and the activity log are not affected. If you restore a dump, use one that is less than 80 days old: the nodes still report their work of the last days, and with an older dump the panel may already have removed what these reports belong to.

## Restore drills

Test restores before you need them: after the first backup, after every `recovery rotate`, and regularly (for example quarterly).

### Drill 1: restore in the panel

Restore a recent backup into a test server on the same node (admins can restore into another server on that node or create a new server from a backup). Start it and check that the world, configs and plugins are there.

Check the restore result: a restore can **succeed and still skip entries**. Symlinks that lead out of the server's directory cannot be restored safely and are skipped: absolute ones (their target starts with `/`) and relative ones with too many `..`, for example after a folder with a link was moved. Symlinks whose target is not a valid path here (with a backslash, not in UTF-8, or too long) are skipped as well. The restore result shows how many (`skipped_absolute_symlinks`) and up to 16 example paths (`skipped_sample`), and the panel shows a warning. In v1 this is visible only when you restore, not when the backup is taken (SPEC-0015 D28(4)). If a server relies on such symlinks, replace them with relative ones that stay inside its directory before you depend on its backups.

### Drill 2: offline recovery without the panel

This proves the recovery words work. Use a separate machine with `halvo` and restic installed, read access to the target (for a disk target its directory, for S3 the bucket), the repository's recovery file from the target's `.halvo-recovery/` directory, and the words:

```sh
umask 077    # the password file below is a secret: 0600
halvo recover --repository /srv/restore/<repository_id> --recovery-file /srv/restore/.halvo-recovery/<repository_id>.<fingerprint>.json --password-fd 3 3>/root/restic-password
# type the 24 words on standard input
restic -r /srv/restore/<repository_id> --password-file /root/restic-password snapshots
restic -r /srv/restore/<repository_id> --password-file /root/restic-password restore latest --target /srv/restore/files
shred -u /root/restic-password
```

`halvo recover` needs no panel database and no network beyond the repository. It reads the words from standard input (never an argument) and writes the repository password to the descriptor given by `--password-fd`, by default to the terminal with a warning. Delete the password file when you are done.

### Drill 3: the panel itself

Rebuild the panel from its recovery kit (the database dump, the master key, the configuration bundle and the version) on a scratch host, as [Panel disaster recovery](disaster-recovery.md) describes; its section [Practise it](disaster-recovery.md#practise-it) says how to keep the nodes out of the test. At the very least, check that the newest dump lists its contents (`pg_restore --list`) and that you can find the exported master key.
