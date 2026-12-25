# Egg catalog: eggs.halvo.dev

Halvo's default egg source is a signed catalog at `https://eggs.halvo.dev`
(decided by Jonas on 2026-12-16). It holds Halvo's bundled default eggs and
curated or community eggs pinned to a commit, all as `halvo.egg/v1`. This
page covers the build, the verification, Jonas's offline signing, the
upload, the host layout and the Cloudflare setup, and when to re-sign.

The catalog has **its own signing key**, separate from the release keys.
The panel trusts only the catalog public keys compiled into it
(`CatalogKeys` in `internal/shared/release/catalogkeys.go`); a release key
never verifies an egg index and the catalog key never verifies a release.
Neither Cloudflare nor GitHub can change what a panel imports: they can
only make a fetch fail. **The private catalog key never goes into CI, the
repository or a chat.** CI builds the unsigned catalog and checks the
published one; it never signs, holds no key and cannot upload.

## Status

| Part | State |
|---|---|
| Catalog key | Not generated yet. Both slots of `CatalogKeys` are empty placeholders. While they are empty, panels refuse the default catalog (fail closed) and show it as not valid. |
| Pipeline | `tools/eggcatalog`, `task eggcatalog:*`, `.github/workflows/egg-catalog.yml` (this page). |
| Host | Not set up yet: DNS and redirect rules in [Cloudflare setup](#cloudflare-setup-once). |
| Default source URL | Changed to `https://eggs.halvo.dev/index.json` by a later task; the seed still names the placeholder host. |

Order for the first publication: generate the key, enter its public key
in a reviewed commit, set up the host, then build, sign and upload. Panels
accept the catalog from the first release that ships with the key.

## What the catalog is

| File | Content |
|---|---|
| `index.json` | The egg index of SPEC-0012 D24: `{schema: 1, eggs: [{id, name, description, tags, egg_url, sha256, format}], issued_at, expires_at}`. At most 1 MiB and 1 000 entries, every `egg_url` an absolute https URL, `expires_at` at most 30 days after `issued_at`. |
| `index.json.sigs` | The detached signature document in the release D1 format: one prehashed minisign signature of the catalog key over the exact bytes of `index.json`. |
| `eggs/<id>/<sha256>.json` | One egg in canonical `halvo.egg/v1`, named by its SHA-256, at most the egg import limit (2 MiB). A changed egg gets a new name; a published file never changes. |

The panel fetches the index and its `.sigs` (at most 1 MiB and 16 KiB,
20 s per request, at most three https redirects), checks the signature
before it parses anything, refuses an expired index, one issued more than
24 hours in the future and one older than the last accepted index, and
never falls back to an unsigned default source. An egg is installed only
through the normal import preview, after its SHA-256 matched the entry.

The input is [`tools/eggcatalog/catalog.yaml`](../../tools/eggcatalog/catalog.yaml).
Each entry has an ID, exactly one source and its license:

- `bundled: paper.json` is a default egg of `internal/panel/eggs/defaults`.
  With `include_all_bundled: true` every default egg that no entry names
  joins on its own, so a new bundled egg needs no change to the catalog.
- `file: curated/<name>.json` is a curated egg next to `catalog.yaml`.
- `upstream:` is a community egg: a `raw.githubusercontent.com` URL with a
  full 40-digit commit ID and the file's SHA-256. The build refuses any
  other bytes.

Every egg goes through the SPEC-0002 importer and must import without
errors. The catalog stores the resulting definition, and the stored file
must import again to the same definition. `license` is an SPDX identifier
from a short allowlist (`AGPL-3.0-only`, `MIT`, `Apache-2.0` and a few
more); anything else needs a review first.

## Host layout

| URL | Content | Caching |
|---|---|---|
| `https://eggs.halvo.dev/index.json` | the index | short (see below) |
| `https://eggs.halvo.dev/index.json.sigs` | its signature document | short |
| `https://eggs.halvo.dev/eggs/<id>/<sha256>.json` | one egg | immutable |

The host follows the pattern of [get.halvo.dev](get-halvo-dev.md): it
stores nothing. Cloudflare answers every request with a **302** to an
asset of the fixed GitHub pre-release `egg-catalog` of `halvo-dev/halvo`.
GitHub release assets are flat, so `eggs/<id>/<sha256>.json` is stored as
the asset `egg-<id>-<sha256>.json`. The panel follows the redirect
(eggs.halvo.dev → github.com → GitHub's asset host, two hops).

**Caching.** Cloudflare answers a Single Redirect before its cache and adds
no `Cache-Control`, and a 302 is not cached by clients, so a new index is
visible as soon as its assets are replaced on GitHub. Do not add a Cache
Rule, Page Rule or Worker for `eggs.halvo.dev`. The egg files are
immutable by name; the index and its `.sigs` are replaced in place.

**Alternative (not chosen):** an R2 bucket on the custom domain
`eggs.halvo.dev`, with `Cache-Control: public, max-age=31536000, immutable`
on `eggs/*` and `max-age=300` on `index.json*`. It needs an R2 write token
on Jonas's machine and has no GitHub release history. The redirect
pattern is the one decided on 2026-12-16.

## Cloudflare setup (once)

Jonas does this in the Cloudflare zone `halvo.dev` and on GitHub. Checked
against the same Cloudflare features as get.halvo.dev (Single Redirects
with wildcard patterns, December 2026).

1. Create the pre-release that holds the assets (normal user):

   ```sh
   gh release create egg-catalog --repo halvo-dev/halvo --prerelease --latest=false \
     --title "Egg catalog" \
     --notes "Assets of https://eggs.halvo.dev (docs/release/egg-catalog.md). Signed with the catalog key; never a Halvo release."
   ```

   The tag `egg-catalog` is not a `v*` tag, so the release tooling, the
   tag ruleset and GitHub's "Latest" (which serves `install.sh`) ignore it.
   Never mark it as the latest release.

2. DNS:

   | Type | Name | Content | Proxy status |
   |---|---|---|---|
   | `AAAA` | `eggs` | `100::` | Proxied (orange cloud) |

   Keep **Always Use HTTPS** on (SSL/TLS → Edge Certificates).

3. **Rules → Redirect Rules → Single Redirects**, one rule each. Every
   rule: **Wildcard pattern**, **Status code 302**, **Preserve query string
   off**. Never 301 or 308: they may be cached forever.

   | # | Name | Request URL | Target URL |
   |---|---|---|---|
   | 1 | catalog index | `https://eggs.halvo.dev/index.json*` | `https://github.com/halvo-dev/halvo/releases/download/egg-catalog/index.json${1}` |
   | 2 | catalog eggs | `https://eggs.halvo.dev/eggs/*/*` | `https://github.com/halvo-dev/halvo/releases/download/egg-catalog/egg-${1}-${2}` |

   `${1}` in rule 1 is `.sigs` or nothing. Entry IDs contain no `/`, so
   rule 2 splits `eggs/<id>/<sha256>.json` exactly once. The mapping is
   `redirectAsset` in `tools/eggcatalog/assets.go`, which the tests check
   against these rows.

4. After the first upload, check:

   ```sh
   dig +short eggs.halvo.dev AAAA
   for p in index.json index.json.sigs; do
     curl -sSI "https://eggs.halvo.dev/$p" | tr -d '\r' | grep -iE '^(HTTP|location)'
   done
   #   expect 302 to .../releases/download/egg-catalog/<file>
   task eggcatalog:check-live
   ```

   Then let CI check the catalog daily:
   `gh variable set HALVO_EGG_CATALOG_LIVE --body true --repo halvo-dev/halvo`.

## Generate the catalog key (once, offline)

Like the release keys ([release keys §1](release-keys.md#1-generate-offline)),
only Jonas runs these commands; no agent runs them or reads the result.
Generate the key as `halvo-sign`, inside the attached key image, so the
files belong to that user from the start:

```sh
hdiutil attach -owners on -nobrowse -mountpoint ~/halvo-key ~/HALVO-RELEASE-KEY.dmg
umask 077
mkdir -p ~/halvo-key/catalog-keys
/usr/local/bin/minisign -G \
  -p ~/halvo-key/catalog-keys/halvo-catalog-1.pub \
  -s ~/halvo-key/catalog-keys/halvo-catalog-1.key
hdiutil detach ~/halvo-key
```

Enter a strong unique password at minisign's prompt (a different one from
the release key's). Never use `-W`, never put the password in an
argument. Refresh the offline backups of the image as in
[release keys §2](release-keys.md#2-store-and-verify-recovery).

Then establish the trust root: copy **only** `halvo-catalog-1.pub` to the
reviewed checkout. In one S-16 reviewed commit, enter its key line in slot 1
of `CatalogKeys` (`internal/shared/release/catalogkeys.go`), update
`TestCatalogKeySlots` to pin it, and fill the catalog row in
[release keys](release-keys.md#catalog-key). Panels accept the catalog
from the first release built from that commit.

## Build

```sh
task eggcatalog:build OUT=dist/egg-catalog
task eggcatalog:build OUT=dist/egg-catalog ISSUED_AT=2026-12-20T09:00:00Z EXPIRES_AT=2027-01-19T09:00:00Z
task eggcatalog:verify DIR=dist/egg-catalog UNSIGNED=true
```

`ISSUED_AT` defaults to the commit time of `HEAD` and `EXPIRES_AT` to
30 days after it, so a local build of a commit equals CI's build of that
commit byte for byte. The build refuses anything that would break an
eggindex rule (more than 1 000 eggs, an index above 1 MiB, a non-https or
malformed URL, an invalid ID, name or tag, more than 30 days of validity,
an egg with import errors or above the import limit, a wrong upstream
SHA-256). `OUT` must be new, empty or an earlier catalog build.

CI (`.github/workflows/egg-catalog.yml`) runs the build twice on every
change to the catalog inputs, compares both, verifies the result and
uploads the tree as the artifact `egg-catalog-unsigned` (kept 30 days).
Only on a push to `main`, a separate `attest` job, which runs no
repository code, attests the build provenance of every artifact file;
pull requests and runs started by hand get no attestation, so an
attestation always names `refs/heads/main` and the commit it was built
from. The build and check jobs can only read the repository; no job has
a secret, signs or uploads to the host.

## Sign and publish

Two macOS users, as for releases ([release quickstart](quickstart.md)):
the normal user runs builds and uploads, the signing user `halvo-sign`
only signs. Do this after every change to the catalog on `main` and at
least every 30 days ([Re-sign](#re-sign)).

**Every run uses a new, empty directory** below
`/Users/Shared/halvo-egg-catalog`, named after the time it starts
(`STAMP`), and a new signature path. Never reuse a directory or `.sigs`
file of an earlier run: `mkdir` below fails on an existing directory,
`eggcatalog assets` refuses a non-empty `-out` and `eggcatalog sign`
refuses an existing `.sigs` file.

1. Normal user: pick the commit of the latest attested build of `main`,
   create this run's directory and rebuild that commit into it.

   ```sh
   gh run list --repo halvo-dev/halvo --workflow egg-catalog.yml \
     --branch main --event push --status success --limit 1 --json databaseId,headSha
   COMMIT=<headSha of that run>
   STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
   RUN="/Users/Shared/halvo-egg-catalog/$STAMP"
   mkdir -p /Users/Shared/halvo-egg-catalog
   mkdir "$RUN"   # fails if it exists: start again with a new STAMP
   git fetch origin && git checkout --detach "$COMMIT"
   task eggcatalog:build OUT="$RUN/reference"
   ```

2. Normal user: check that every file of the rebuild is exactly what the
   `attest` job of a push to `main` attested for that commit, then build
   the tree to sign with today's date.

   ```sh
   attested() (
     cd "$RUN/reference" || exit 1
     for f in index.json eggs/*/*.json; do
       gh attestation verify "$f" --repo halvo-dev/halvo \
         --signer-workflow halvo-dev/halvo/.github/workflows/egg-catalog.yml \
         --source-ref refs/heads/main --source-digest "$COMMIT" \
         --deny-self-hosted-runners || exit 1
     done
   )
   attested \
     && task eggcatalog:verify DIR="$RUN/reference" UNSIGNED=true \
     && task eggcatalog:build OUT="$RUN/sign" ISSUED_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
     && echo "attested and built: STAMP=$STAMP"   # the signing user needs STAMP
   ```

   The build runs only after every file verified: `attested` leaves at
   the first file without a matching attestation with a non-zero status
   (explicitly with `|| exit 1`: shells ignore `set -e` in a function
   called from an `&&` list), and `eggcatalog:verify` refuses any file
   outside the catalog layout, so no file escapes the loop. Without the
   final `attested and built` line, do not go on to sign. The CI artifact of that run (`gh run download <run ID>
   --name egg-catalog-unsigned`) holds the same bytes while it is kept;
   the attestation outlives it.

3. Signing user: switch to `halvo-sign` through fast user switching or the
   login window (never `su`, `sudo -u` or `ssh`). Build the tool from the
   reviewed `main` commit **before** you attach the key image, then sign
   into this run's own signature path and detach:

   ```sh
   STAMP=<value printed in step 2>
   RUN="/Users/Shared/halvo-egg-catalog/$STAMP"
   cd ~/halvo && git fetch origin && git checkout --detach <reviewed main commit>
   CGO_ENABLED=0 GOFLAGS=-mod=readonly GOTOOLCHAIN="go$(awk '/^toolchain /{sub("go","",$2); print $2}' go.mod)" \
     go build -trimpath -o ~/halvo-eggcatalog ./tools/eggcatalog
   codesign --force -s - -o runtime ~/halvo-eggcatalog
   hdiutil attach -owners on -nobrowse -mountpoint ~/halvo-key ~/HALVO-RELEASE-KEY.dmg
   ~/halvo-eggcatalog sign \
     -dir "$RUN/sign" \
     -reference "$RUN/reference" \
     -pubkey ~/halvo-key/catalog-keys/halvo-catalog-1.pub \
     -seckey ~/halvo-key/catalog-keys/halvo-catalog-1.key \
     -minisign /usr/local/bin/minisign \
     -sigs "/Users/Shared/halvo-egg-catalog-$STAMP.sigs"
   hdiutil detach ~/halvo-key
   ```

   `eggcatalog sign` has the safeguards of `release sign`: it refuses to
   run as root, with `DYLD_*`/`LD_*` variables or with a user-writable
   `PATH` entry ahead of the system directories, and requires a root-owned
   `minisign` (with root-owned libraries) that it re-hashes before it
   starts. It refuses an existing `.sigs` file, verifies both trees with
   the panel's checks, refuses when the tree to sign differs from the
   attested rebuild in anything but `issued_at` and `expires_at`, refuses
   a release key, shows a summary and waits for you to type `sign`. Enter
   the key password only at minisign's prompt. The new signature must
   verify through the panel's catalog checker before the file is written.

4. Normal user, in the shell of steps 1 and 2 (or with `STAMP` and `RUN`
   set again): put the signature into the tree, write the flat assets
   into this run's directory and upload them, egg files first.

   ```sh
   cp "/Users/Shared/halvo-egg-catalog-$STAMP.sigs" "$RUN/sign/index.json.sigs"
   task eggcatalog:verify DIR="$RUN/sign"
   go run ./tools/eggcatalog assets -dir "$RUN/sign" -out "$RUN/assets"
   gh release upload egg-catalog --repo halvo-dev/halvo --clobber "$RUN"/assets/egg-*.json
   gh release upload egg-catalog --repo halvo-dev/halvo --clobber \
     "$RUN/assets/index.json" "$RUN/assets/index.json.sigs"
   task eggcatalog:check-live
   ```

   Until a release ships with the catalog key, add
   `PUBKEY=<path to halvo-catalog-1.pub>` to the `verify` and `check-live`
   tasks and `-pubkey <path>` to `assets`; afterwards they use the built-in
   key. Egg files of earlier catalogs stay as assets, so a panel holding
   the previous index can still import from it. For the seconds between
   the two index uploads a panel may see the new index with the old
   signature: it refuses that pair, keeps its last accepted index and
   succeeds on its next refresh.

## Re-sign

An index is valid for at most 30 days. After `expires_at` panels no
longer list or import its eggs (they keep the last index they accepted
but treat it as expired). **Re-sign every 30 days at the latest**: in
practice every three weeks, or as soon as `check-live` warns. Re-signing
is the whole [Sign and publish](#sign-and-publish) procedure with a new
run directory (a new `STAMP`) and the latest attested commit of `main`;
usually only `index.json` and its `.sigs` change.

`task eggcatalog:check-live` fetches the published index, its `.sigs` and
every egg with the panel's limits, verifies them with the built-in
catalog key, **warns** when the index expires within 10 days and **fails**
once it has expired. The scheduled job of the workflow runs it daily
(once `HALVO_EGG_CATALOG_LIVE` is `true`) and shows the warning as an
annotation on the run.

## Rotation

Slot 2 of `CatalogKeys` is for a second catalog key. Rotation works like
[release key rotation](release-keys.md#5-second-slot-and-rotation): a
release that trusts both keys ships first, then the catalog is signed
with the new key. `eggcatalog sign` writes one signature per run; a
catalog signed with both keys during an overlap needs a follow-up change
to the tool.

## Commands

| Command | Who | What |
|---|---|---|
| `task eggcatalog:build OUT=<dir>` | anyone, CI | builds the unsigned catalog (`ISSUED_AT`, `EXPIRES_AT`, `CACHE` optional) |
| `task eggcatalog:verify DIR=<dir>` | anyone | checks a signed tree as the panel does (`UNSIGNED=true`, `PUBKEY=<file>`) |
| `task eggcatalog:check-live` | anyone, CI | checks `https://eggs.halvo.dev` (`PUBKEY=<file>` before the key ships) |
| `eggcatalog sign …` | `halvo-sign` only | signs `index.json` with the offline catalog key |
| `go run ./tools/eggcatalog assets -dir <dir> -out <dir>` | normal user | writes the flat release assets and prints the upload commands |
