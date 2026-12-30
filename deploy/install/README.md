# Install scripts

The one-command installers of SPEC-0012 (D7, D18, D19, D22, D31, D42, D43)
and their tests. Both scripts are release artifacts: `tools/release` copies
them unchanged into every release and lists them in the signed manifest.

| Script | Installs | Log |
|---|---|---|
| `install.sh` | PostgreSQL 18 from apt.postgresql.org, the `halvo` package, two database logins, the panel | `/var/log/halvo-install.log` |
| `node.sh` | Docker CE from download.docker.com (only if no Docker is present), the `halvod` package, the enrollment | `/var/log/halvo-node-install.log` |

For signature verification before execution, use
[Checking a script before running it](#checking-a-script-before-running-it-d7).
The one-command alternatives below trust TLS to the download host.

```sh
curl -fsSL https://get.halvo.dev/channels/install.sh | sudo bash -s -- --channel beta [--https-port 443] [--http-port 80] [--open-firewall]
curl -fsSL https://get.halvo.dev/channels/node.sh | sudo bash -s -- --channel beta --panel https://panel.example.com [--fingerprint <sha256>] [--token-file /root/halvo-token] [--local] \
  [--tls-cert <file> --tls-key <file> | --tls-acme-domain <name>] [--public-host <host>] [--open-firewall]
```

The short addresses `https://get.halvo.dev/install.sh` and `/node.sh` follow
the latest stable release and answer 404 until there is one.

`--help` lists every option. The node script reads the one-time token from
a `0600` file (`--token-file`) or asks for it on the terminal; `--token
<token>` (D22) still works but shows the token to other users in `ps` for
the whole run, so the script warns. The panel's node page shows the exact node
command without a token (the script asks for it; the page shows the token to
paste, TASK-0186); with "use this server as a node" in the setup wizard it carries
`--local`.

## What the scripts guarantee

- **Verified packages, no Halvo APT repository (D31).** Each script
  downloads the channel index, the manifest and the `.deb`, checks the
  minisign signatures (BLAKE2b-512 prehashed Ed25519 and the global
  signature, verified with OpenSSL against `HALVO_RELEASE_KEYS`), the index
  expiry and date (D2, D48), that the manifest is the one the index lists,
  product, version and channel (D38(8)), and the package's size and
  SHA-256. Only then `apt-get install ./<file>.deb` installs the local
  file. All of this, the downgrade refusal and the empty-key refusal happen
  before any third-party repository (PGDG, Docker) or package is added;
  only `ca-certificates`, `curl`, `openssl` and `iproute2` from the
  distribution may come first. The index must be valid for at most 30 days,
  is checked for expiry again right before the package is installed
  (D48(1)), and must not be older than the last accepted one; a first
  install stores it as the update helper's (`/var/lib/halvo-update/private/
  index-state.json`) or halvod's (`/var/lib/halvod/update-index-state.json`)
  first high-water mark (D2, D38(8)). Prerelease versions are compared as
  the package writes them (`1.0.0-beta.1` is `1.0.0~beta.1`). No Halvo source is added to APT. `HALVO_RELEASE_KEYS` holds the same
  keys as `internal/shared/release/keys.go` and is empty until Jonas enters
  the production keys; until then the scripts refuse with
  `release_keys_missing`, like the binaries (D4). The PostgreSQL and Docker
  repository keys are pinned in the scripts (fingerprints
  `B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8` and
  `9DC858229FC7DD38854AE2D88D81803C0EBFCD88`), not fetched.
- **A broken dpkg state stops before the first `apt-get` (TASK-0251).**
  After the system checks and before the work directory, the first
  `apt-get` or any download, both scripts read `/var/lib/dpkg/updates/`:
  a file with an all-digit name is the journal of an interrupted dpkg run
  (the signal `apt-get check` uses for "dpkg was interrupted"; it needs no
  process and no lock and still works when dpkg cannot parse the journal).
  They then stop with `dpkg_interrupted` and print `sudo dpkg --configure
  -a` as the fix; when a journal file holds only zero bytes they also say
  the provider image is broken (reinstall from a different image or ask the
  provider). They never repair dpkg. A dpkg lock held by another package
  manager (for example `unattended-upgrades` on the first boot, found in
  `/proc/locks` by the lock files' inode) is not reported as interrupted:
  the scripts wait up to 10 minutes for it before the check, then stop
  with `dpkg_locked`; every `apt-get` also passes
  `-o DPkg::Lock::Timeout=600`.
- **Idempotent.** A re-run keeps `/etc/halvo/halvo.env`, `update.env`,
  `halvod.env` (each written only if missing, before the package is
  installed, so the package keeps them too; D42; `halvo.env` is `0640
  root:halvo` from the start, and a `root:root 0640` one an interrupted
  older run left is given the group, SPEC-0014 D72), the credential files, the
  database logins and their passwords, the enrollment and Docker. A package
  of the same version is not reinstalled; a newer one is never downgraded
  (downgrades go through `halvo update rollback`).
- **Two database logins (D43).** `halvo_owner` (LOGIN CREATEROLE, owns the
  database, schemas and roles; used only by `halvo migrate`) and `halvo`
  (runtime login, no CREATEROLE). Their URLs are the credential files
  `/etc/halvo/credentials/database-owner-url` and `database-url` (`0600
  root`); the passwords reach `psql` on standard input only. `halvo migrate`
  runs as the panel user with a private copy of the credentials
  (`CREDENTIALS_DIRECTORY`, a `0700` directory in `/run` that every exit,
  error and HUP/INT/TERM removes), so the owner URL is never in an
  argument, the environment or the log. `halvo.env` holds no secret and no database URL.
- **Setup code on the terminal only (D19, D45(7)).** `halvo setup code`
  prints the URL (never with the code), the code and the certificate
  fingerprint to the terminal; its log lines go to the install log without
  them. The script then names the terminal steps of the wizard (D33):
  `sudo halvo recovery init` and `sudo halvo master-key export --out FILE`.
- **Docker (D22, SPEC-0004 § Behavior 14).** Docker from snap is refused
  with the fix (D-SYS-14). Docker CE is installed only if no Docker is
  present; then `halvod setup-docker --fresh-install` writes Halvo's
  settings and Docker restarts once. An existing Docker and its
  `daemon.json` are never changed; `halvod doctor` shows its warnings
  instead. No device is ever formatted.
- **Rootless Docker only on request (SPEC-0017 D15).** `node.sh
  --docker-mode rootless` runs Docker as the user `halvo-docker`, with a
  range of subordinate IDs and a systemd user service, and masks the Docker
  that runs as root. A re-run keeps the mode; it cannot be changed on an
  existing node. Without the option nothing of this is installed.
  `test/install/rootless.sh` proves it against a real Docker, and
  [`docs/operator/rootless.md`](../../docs/operator/rootless.md) has the
  differences.
- **The firewall changes only on request (audit J-10).** With an active
  `ufw` or `firewalld`, each script checks the ports it configured (panel:
  `HALVO_LISTEN` and `HALVO_HTTP_LISTEN`, default 443 and 80; node:
  `HALVOD_LISTEN` and `HALVOD_SFTP_LISTEN`, default 8443 and 2022; loopback
  listeners and a disabled SFTP are skipped). It reads ufw's rules files or
  asks `firewall-cmd --query-port`, and prints the exact allow commands for
  every port that is not allowed. Only `--open-firewall` runs them (for
  firewalld the permanent and the runtime rule, never `--reload`) and then
  checks again; a port that is still not allowed stops the script. The node
  script also notes that Docker-published game ports bypass ufw.
- **Every user value is validated and quoted (S-12).** Values reach
  programs as `--flag=value`, after `--`, or through `--url`; nothing is
  evaluated, `/etc/os-release` is read, not sourced. The enrollment token
  reaches `halvod enroll` only through a `0600` file.
- **Truncated downloads do nothing (D7).** The scripts only define
  functions; the last line, `main "$@"`, starts them.

## Checking a script before running it (D7)

```sh
HALVO_RELEASE_URL='https://get.halvo.dev/releases/<version>'
HALVO_RELEASE_KEY='<Halvo release public key>'
curl --proto '=https' --proto-redir '=https' -fsSLo install.sh "$HALVO_RELEASE_URL/install.sh" &&
curl --proto '=https' --proto-redir '=https' -fsSLo install.sh.minisig "$HALVO_RELEASE_URL/install.sh.minisig" &&
minisign -Vm install.sh -P "$HALVO_RELEASE_KEY" &&
sudo bash install.sh
```

Install `minisign` for this optional check (for example
`sudo apt-get install minisign` on Ubuntu/Debian). Replace the URL and public
key placeholders; obtain the key from a trusted channel independent of the
download host and compare its key ID with the release announcement. The
`&&` chain stops before execution if either download or verification fails.
For a node, replace every `install.sh` in the block with `node.sh` and pass
the node options to `sudo bash node.sh`.

Each release publishes both scripts with `.minisig` (standard minisign) and
`.sigs` (the index signature format) sidecars, made outside CI with the same
release key as the index. See [the signature layout](../../docs/release/install-script-signatures.md)
for publication and key rotation.

Piping `curl` into `bash` trusts TLS to the download host (T-I02 residual).
With `cosign` installed, `--verify-sigstore` (D5) also checks the
package's keyless Sigstore signature (`<package>.sigstore.json`, identity
`release.yml` of `halvo-dev/halvo` at the release tag, ADR-0041). It is an
additional check; minisign stays the trust root.
`docs/release.md` shows the `cosign verify-blob` and `gh attestation
verify` commands for checking by hand.

## Node data directory

- halvod keeps its state in its own root `/var/lib/halvod` (0700 root:
  enrollment, `daemon.db`, install scripts, backups, update state and the
  ACME cache; SPEC-0012 D53). The panel's `/var/lib/halvo` is separate, so
  one host can run the panel and a node (`node.sh --local`). halvod never
  changes the mode or owner of an existing directory: it refuses a
  group- or world-writable state or servers directory (or the parent it
  would create one in) and names it.
- The servers directory (`--servers-dir`, default `/var/lib/halvod/servers`)
  must be on a **case-sensitive** filesystem: server files may differ only
  in case. `node.sh` refuses a case-insensitive one.
- For enforced disk limits it should be XFS with `prjquota` (or ext4 with
  the `project` feature and `prjquota`); otherwise disk usage is measured
  (SPEC-0004 § Behavior 14.2). `node.sh` prints the commands for a
  dedicated volume and never runs them.
- A separate filesystem for `/var/lib/docker` is recommended, not required
  (§ Behavior 14.3).
- A custom `--servers-dir` is written to `/etc/halvo/halvod.env` as
  `HALVOD_SERVERS_DIR`. `halvod uninstall` uses its own flags, not the env
  file (TASK-0115 L6): pass the same `--servers-dir`; `node.sh` prints the
  exact command.
- Logs go to journald; size its storage with `SystemMaxUse=` in
  `/etc/systemd/journald.conf` (SPEC-0014 D6).

## A self-signed panel certificate

Without a domain the panel uses a self-signed certificate (D21). While the
panel serves it for the host of its public URL, the node page shows its
SHA-256 fingerprint and both node commands carry `--fingerprint <sha256>`
(TASK-0186); `halvo setup code` prints the same fingerprint.

`node.sh --fingerprint` first compares the certificate the panel serves
with the fingerprint and refuses on a mismatch before anything is
installed (with `--local` it reads it from 127.0.0.1). It then passes the
pin to `halvod enroll --fingerprint`, which checks the certificate again in
its own TLS handshake, enrolls trusting exactly that certificate and stores
it as `/var/lib/halvod/panel.pem` (its fingerprint is in `node.json`).
That exact certificate is the only trust anchor for enrollment and
halvod's panel link; system roots cannot authorize a replacement. Any
certificate change, including switching the panel from self-signed to
ACME, leaves pinned nodes offline. halvod keeps retrying and logs the old
and new fingerprints and how to re-pin:
create a new enrollment token on the node page and run
`halvod enroll --force --panel <url> --fingerprint <new> --token-file <file>`.

Verify the new certificate through a trusted channel, create a fresh token
on the node page, run the command and restart halvod. An ACME certificate
pinned this way needs another re-pin on renewal. To adopt normal CA trust,
verify that the panel now serves a publicly trusted certificate and
re-enroll with `--force` and a fresh token, omitting `--fingerprint`, then
restart halvod. Unpinned nodes use system roots and accept normal ACME
renewals.

Without a pin, enrolling against a certificate halvod does not trust fails
with "the panel certificate is not trusted; pass --fingerprint (shown on the
node page)"; the token is not used. `halvod enroll` exits 3 for an untrusted
or mismatching certificate and 4 for a token the panel refused, and
`node.sh` names the cause.

Nodes set up by an older `node.sh` trusted the pinned certificate through
`/etc/halvo/panel-trust/` and `SSL_CERT_DIR` in `halvod.env`. A re-run
removes the exact legacy env line and root-owned regular `panel.pem` once
halvod holds its own pin; it removes the directory only when empty and
preserves unknown content, symlinks and non-root-owned files with a warning.
An enrolled node without its own pin
keeps them (the script says how to re-enroll with `--fingerprint`).

## The node's data-path certificate

Browsers talk to halvod directly for the console and the file manager, so
halvod always serves TLS on its data-path port (default 8443); it never
falls back to cleartext or makes a certificate itself (SPEC-0012 D52).
`node.sh` sets it up once in `/etc/halvo/halvod.env`:

- `--tls-cert FILE --tls-key FILE`: your own certificate (for example from
  certbot), written as `HALVOD_TLS_CERT`/`HALVOD_TLS_KEY`. The script refuses
  a pair halvod could not load (not PEM, an encrypted key, a key of another
  certificate) and warns when the key is readable by others or the
  certificate does not name `--public-host`. halvod picks up renewed files by
  itself.
- `--tls-acme-domain NAME`: halvod obtains and renews a Let's Encrypt
  certificate for exactly `NAME` (cache `/var/lib/halvod/acme`, root
  `0700`). The CA validates on port 443 (TLS-ALPN-01), so the script also
  sets `HALVOD_LISTEN=:443`; the port must be free and reachable from the
  internet, and `NAME` must resolve to this server. A failed order is
  retried after 20 minutes, doubling up to 6 hours; the schedule is kept in
  the cache, so restarts do not order sooner (at most 3 orders an hour,
  below Let's Encrypt's limit of 5 failed validations). `--public-host`, if
  given, must be `NAME`. On any other port halvod
  refuses an ACME domain; use certificate files there. The node's public URL
  on the panel is then `https://NAME`.
- Neither: a self-signed certificate (ECDSA P-256, valid 10 years) for the
  node's public host, `--public-host` or else the first address of
  `hostname -I` (the enrollment does not tell the node the public URL the
  panel has for it), in `/etc/halvo/halvod-tls/` (directory `0700`, key `0600`,
  certificate `0644`, all root). The script prints its SHA-256
  fingerprint. The install command on the panel's node page passes the host
  of the node's public URL as `--public-host`; without it the script warns
  which address the certificate names. A re-run with a `--public-host` the
  kept certificate does not name warns and says how to replace it.

A re-run keeps an existing TLS setting and the certificate files; a
`halvod.env` from an older script without one gets only the missing lines.
`halvod uninstall` keeps `/etc/halvo/halvod-tls/`; `--purge` deletes it with
its key.

**One-time browser trust (self-signed only).** Like the panel's
self-signed certificate (T-I04), the browser does not trust the node's
certificate, and the console and file manager stay blank until it does.
Open the node's public URL once (for example `https://203.0.113.7:8443/`), compare the fingerprint the browser shows with
the one `node.sh` printed, and accept the certificate for this site. Do it
again in every browser, and after replacing the certificate. To get rid of
the step, give the node a DNS name and re-install the TLS setting with
`--tls-acme-domain` or your own certificate files (remove the
`HALVOD_TLS_*` lines from `halvod.env` first, since a re-run keeps them).

## Tests

`test/` holds the bats tests (AC-07): every check and abort message, the
verification chain with real signatures (a throwaway key made with OpenSSL,
plus a vector generated by the Go verifier's test helper in
`test/fixtures/go-vector/`), full runs of both scripts with stubs for the
package manager, systemd, PostgreSQL, halvo and halvod, re-runs, Docker
snap, an existing Docker, and the Compose files. They need root and run in
a disposable container per distribution (they create users and root-owned
files):

```sh
shellcheck deploy/install/*.sh deploy/compose/*.sh   # shellcheck 0.11.0 (docs/licenses.md)
for img in ubuntu:24.04 ubuntu:26.04 debian:12 debian:13; do
  docker run --rm -v "$PWD":/src -w /src "$img" bash -c \
    'apt-get update -qq && apt-get install -y -qq bats >/dev/null && bats deploy/install/test' || exit 1
done
```

The tests install `openssl` in the container if it is missing. They use
only bats-core; bats-support and bats-assert are not needed.
