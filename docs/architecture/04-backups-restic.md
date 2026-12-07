# 04 – Backups with restic

As of: 2026-11-22 · Part of [Architecture v1](README.md)

**Fixed:** restic in v1, targets local and S3-compatible ([ADR-0013](../decisions/0013-backups-with-restic.md)); the panel generates and manages the restic key per server, plus an admin recovery key ([ADR-0014](../decisions/0014-restic-key-management.md)).

## 1. Integration

**Recommendation.**

- The daemon calls the **restic binary** (with `--json`) instead of embedding restic as a Go library. restic has no stable Go API; its packages live under `internal/`. The binary is shipped in a **pinned version** and verified by checksum before start. Current: restic 0.19.0 (June 2026) ([restic Blog](https://restic.net/blog/2026-06-09/restic-0.19.0-released/)).
- **One repository per server** (not per node). This makes the key per server (ADR-0014) a real boundary too: a node can only read the repositories of the servers for which the panel gives it the key.
- The key arrives per operation over the control channel and is passed to restic only via environment variable/file descriptor, never written to disk.
- Snapshots carry the tags `halvo:server=<id>`, `halvo:backup=<id>`. The server description for "create server from backup" (P-SRV-08, D-BACKUP-02) is stored as an additional file `.halvo/server.json` in the snapshot.
- **Download** (P-UI-07, D-BACKUP-05): `restic dump --archive zip|tar` streams the snapshot as an archive directly into the HTTP response to the browser (backup download token, 02 §4). No intermediate storage on disk.
- **Restore:** into a staging directory, verification, then swap; "empty directory first" only after successful verification (D-BACKUP-03). Progress as an event, not per file.
- Consistency before the snapshot (e.g. `save-off`/`save-all` for Minecraft) is v2 (ADR-0013); v1 offers a generic hook "command before/after backup" from the egg, if that is wanted within the parity scope.

## 2. Responsibility panel vs. daemon

| Task | Who |
|---|---|
| Generate key, store it encrypted | Panel |
| Backup limit, throttle, locks, rotation (which snapshots go) | Panel (D-BACKUP-06) |
| `backup`, `restore`, `dump` | The server's daemon |
| `forget` and `prune` | **Only the panel** (or its worker), never the node |
| Restore tests (regular, sample) | Panel job via a node |

## 3. Deletion protection against compromised nodes (decided, ADR-0022)

### What the research shows

- **Append-only** is the established means: the storage allows writing and reading, but no deletion or overwriting. restic's `rest-server` has `--append-only` for this, plus `--private-repos` (each user only sees their own subdirectory) and `--max-size` ([rest-server README](https://raw.githubusercontent.com/restic/rest-server/master/README.md)). For other backends, including S3, `rclone serve restic --append-only` can be put in front ([rclone serve restic](https://rclone.org/commands/rclone_serve_restic/), [rustic docs](https://rustic.cli.rs/docs/commands/forget/security_considerations_append_only.html)).
- `forget`/`prune` need full access; they should run from a separate, well-secured client ([rustic docs](https://rustic.cli.rs/docs/commands/forget/security_considerations_append_only.html)).
- **Known gap:** a compromised client can inject backdated empty snapshots. A normal `forget --keep-weekly …` then deletes the real backups in favor of the fake ones. `--keep-within` is recommended; in the restic forum this is discussed as incomplete (proposal `--max-backdate`, June 2025) ([rustic docs](https://rustic.cli.rs/docs/commands/forget/security_considerations_append_only.html), [restic forum](https://forum.restic.net/t/security-suggestion-for-append-only-servers/9785)).
- **S3 directly with restricted keys** works poorly: restic must delete lock files, a key without delete permission fails; Object Lock and versioning only help as a second layer and depend on the provider ([restic forum](https://forum.restic.net/t/any-way-to-get-restic-to-work-with-s3-object-locking-or-a-read-only-key/6858)).
- **Locally on the node** there is no protection: root on the node can always delete its disk.

### Halvo's own countermeasure against the backdating gap

The panel knows every legitimate snapshot, because the daemon reports the snapshot ID after every backup and the panel stores it with the backup record. **The panel therefore never deletes by policy over the repository contents, but only explicitly per snapshot ID** (`restic forget <id>`), computed from its own database. Snapshots in the repository that the panel does not know are not deleted but reported as **suspicious** (health page, mail to admins). This way the described attack comes to nothing.

### E-03 – How does Halvo protect backups against a compromised node? (**decided 2026-11-22: option A, [ADR-0022](../decisions/0022-backup-deletion-protection-append-only-gateway.md)**)

| Option | What happens |
|---|---|
| **A: Append-only gateway + deletion only by the panel** (recommendation) | Nodes never write directly to the repository, but through a gateway in append-only mode (`rest-server` for local disks on the backup host, `rclone serve restic --append-only` in front of S3). Each node has its own gateway credentials and only sees the repositories of its servers. S3 credentials live only with the gateway/panel. The panel does `forget`/`prune` per snapshot ID. Cost: one additional component (runs by default as its own systemd service next to the panel, set up by the installer, ADR-0021), backup data flows through this host. |
| B: Nodes access S3 directly, protection via bucket versioning/Object Lock | No additional component. Deleted data can only be recovered via versions, behavior differs per S3 provider, the node holds S3 credentials. |
| C: Document the risk in v1, protection in v2 | Least effort; contradicts the guardrail "protection against deletion by compromised nodes" (04). |

**Independent of the choice:** the target "local on the node" is labeled in the UI as "no protection if the node is compromised" (ADR-0022). Additionally recommended for S3: versioning or Object Lock on the bucket as a second layer.

## 4. Admin recovery key (decided, ADR-0023)

restic allows several keys per repository (`restic key add`); each unlocks the same repository master key.

### E-04 – How is the admin recovery key structured? (**decided 2026-11-22: option A, [ADR-0023](../decisions/0023-recovery-key-one-secret-per-repo.md)**)

> **Clarification after the decision:** a symmetric HKDF derivation requires the panel to know the secret. It is therefore implemented asymmetrically: an X25519 key pair is derived from the 24 words, the panel stores only the public key and encrypts a random recovery password to it per repository (HPKE). Details in ADR-0023.

| Option | What happens |
|---|---|
| **A: One instance secret, derived per repository** (recommendation, chosen) | During installation the panel generates a 256-bit secret and shows it **once** as a word list (e.g. 24 words). ~~For each repository a password is derived from it via HKDF(secret, repository ID) and added as a second key.~~ **Superseded (ADR-0023):** an X25519 key pair is derived from the words; for each repository the panel adds a random recovery password as a second key and encrypts it to the public key (HPKE). The panel does **not** store the secret, only the public key and a check value. Recovery without the panel: `halvo recover --words … --repo …` ~~computes the password offline~~ decrypts the recovery password offline. Rotation: new secret, a job adds new keys and removes old ones. |
| B: One recovery key per backup target | Less damage if one key is lost, but several word lists to manage. |
| C: One fixed recovery key for everything, stored in the panel | Simple, but then it does not protect against loss of the panel DB and is gone along with it in a DB leak. Contradicts the purpose from ADR-0014. |

Note: for A and B: whoever has the secret can read all affected backups. That is unavoidable for a recovery key; so keep it offline only, never in the panel.

### Panel profile (TASK-0415, SPEC-0006 D116–D122)

From v1 on the panel writes an encrypted, versioned **panel profile** to every backup target, so that settings, roles, eggs, schedules and users survive the loss of the panel database together with the backups. It never contains secrets (D117 never-list). v1 only writes it; reading it back is `halvo recover --profile` (D121), and import or restore comes later.

- **Envelope (D116):** the D10 suite (HPKE base mode, DHKEM(X25519, HKDF-SHA256), HKDF-SHA256, ChaCha20Poly1305) to the recovery public key, with its own `info` (`halvo panel profile v1`) and AAD (`instance_id` + `created_at`), so a profile and a recovery file never open as each other. Contracts: `contracts/backup/panel-profile.v1.schema.json` (envelope, ≤ 12 MiB) and `panel-profile-content.v1.schema.json` (plaintext, ≤ 8 MiB).
- **Versions (D117):** the plaintext carries an integer major `profile_version`; a reader of version N accepts 1…N and refuses a higher one before decrypting.
- **Location and writers (D118):** `<target root>/.halvo-profile/<instance_id>.<YYYYMMDDTHHMMSSZ>.json`, written atomically. The panel writes gateway targets directly; a node cannot reach that path through the gateway layout. For `node_local` the panel sends the file in contiguous chunks of ≤ 768 KiB (D122), and the daemon verifies size, SHA-256 and the envelope name before it publishes atomically. The daemon deletes a published profile only on the panel's `RemoveProfileFile`.
- **When (D119):** a one-minute job compares a digest over the sections; it writes at most once per location per 10 minutes and at least daily. It keeps the newest 30 files plus the oldest, and deletes only files this instance recorded.
- **Outdated daemons (D123):** a `node_local` node on an older NodeLink contract is skipped (no command, no failure) and reported as the health warning `profile_daemon_outdated` until it reconnects on a current contract.
- **Failures (D120):** recorded per location with a closed code set and a backoff of up to 1 h. They show up as the `backup_gateway` health warning `profile_failing` and never block the change that caused them.

## 5. Miscellaneous

- **Server keys at rest** in the panel: via envelope encryption with the panel master key, which lives outside the DB (06 §2).
- **Transfer:** the target node gets gateway access to the server's repository; nothing is copied (D-TRANS-04). With a node-local target, selected backups are taken along via `restic copy`.
- **Stuck backups** are marked as failed by a panel job after a timeout; only the panel cleans up restic locks (`unlock`).
- **Restore tests:** a monthly job that runs `restic check --read-data-subset` and a test restore into a temporary directory for a sample (guardrail "A backup is only as good as its restore", 04). Since restic 0.19, `check` can filter by snapshots ([restic Blog](https://restic.net/blog/2026-06-09/restic-0.19.0-released/)).
