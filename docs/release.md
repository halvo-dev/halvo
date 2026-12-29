# Releasing Halvo

This is the release process of SPEC-0012 D6 (with D5, D7, D31, D32 and D46).
**Only Jonas tags, signs and publishes a release** (ADR-0024). No agent, task,
test or workflow run creates or uses a production signing key, pushes a `v*`
tag, signs or publishes a release. The tooling below is tested only with
throwaway keys generated inside the tests.

For the steps of a normal release on one page, see the
[release quickstart](release/quickstart.md).

## What a release is

A release is a directory on the download host `https://get.halvo.dev`
(`update.base_url`, halvod's `--release-url`; ADR-0041). The host stores
nothing: it redirects every path to a GitHub Release asset of the public
repository `halvo-dev/halvo` ([DNS and redirect rules](release/get-halvo-dev.md)):

```text
<base>/channels/<channel>.json        channel index (stable or beta)
<base>/channels/<channel>.json.sigs   its minisign signatures
<base>/releases/<version>/manifest.json
<base>/releases/<version>/manifest.json.sigs
<base>/releases/<version>/<artifact>  every file listed in the manifest
```

The artifacts of version `V` (SemVer without a leading `v`, no build
metadata) for each architecture `A` (`amd64`, `arm64`):

| File | Kind | Content |
|---|---|---|
| `halvo_V_linux_A.tar.gz` | `binary` | `halvo`, `halvod`, `LICENSE` (D31: the signed tarball of the binaries) |
| `halvo_V_linux_A.spdx.json` | `sbom` | SPDX 2.3 of both binaries, from their build information |
| `halvo-packages_V_linux_A.spdx.json` | `sbom` | SPDX 2.3 of both `.deb` packages: their binaries and the pinned backup executables (restic, rest-server, rclone) with version, license and SHA-256 |
| `halvo_V_<codename>_A.deb` | `deb` | the panel package, one entry per codename (`noble`, `resolute`, `bookworm`, `trixie`; same bytes) |
| `halvod_V_<codename>_A.deb` | `deb` | the daemon package, likewise |
| `halvo-panel_V_linux_A.tar` | `image` | the panel image (`docker save` with the containerd image store), for Compose (D14); its `index.json` names the registry digest ([what is checked](#the-image-archive), step 3) |
| `halvo-panel_V_linux_A.spdx.json` | `sbom` | SPDX 2.3 of the panel image (syft, in `release.yml`; [how it is checked](#the-image-sbom)) |
| `halvod_V_linux_A.tar` | `image` | the image of the node daemon ([The node daemon in a container](operator/docker-daemon.md), SPEC-0017 D14), built and checked like the panel image |
| `halvod_V_linux_A.spdx.json` | `sbom` | SPDX 2.3 of the daemon image (syft), checked like the one of the panel image |
| `halvo-sources_V.tar` | `sbom` | the Debian source packages of both images, one file for all architectures ([below](#the-source-packages)). It is no SBOM: clients refuse a manifest with a kind they do not know, so a new kind needs clients that know it first |
| `install.sh`, `node.sh` | `script` | the install scripts (D7), once TASK-0117 adds them |

There is **no APT repository** (D31): no `Packages`, `Release` or
`InRelease` file and no OpenPGP key. The installer and the update helpers
download the manifest and the package, verify both and install the local
file. `task lint` refuses OpenPGP imports in Halvo code and gpg or APT
repository tooling in shipped files (`tools/release check`, D46(1)).

The manifest (D1) and the channel index (D2) are signed with minisign by
Jonas's offline keys. Each `.sigs` file is a JSON document with one entry per
key (`alg: minisign-ed25519`, key ID, signature, trusted comment, global
signature), so a release can carry the signatures of both key slots during a
rotation. Clients verify with the keys built into `internal/shared/release`
(D3, D4); they never verify Sigstore.

## Reproducible builds

`halvo` and `halvod` are built with the Go release named by the `toolchain`
line of `go.mod` (`GOTOOLCHAIN` is set to it), `CGO_ENABLED=0`, `-trimpath`,
`-buildvcs=false`, no build tags, no `GOFLAGS` and no `go env` file
(`GOENV=off`); version, commit and the commit time arrive through `-ldflags
-X`. The commit time is `SOURCE_DATE_EPOCH` for every file time in the
tarballs and packages. Two builds of the same commit are byte-identical; the
test `TestReproducibleBuild` builds twice (the second time with an empty build
cache) and compares the SHA-256. The panel embeds the SPA, so the SPA build
(`pnpm install --frozen-lockfile`, `pnpm --dir web/app run build`) must be
reproducible too; the Node major comes from `.nvmrc` and pnpm from
`packageManager`, and the tool refuses an SPA build with other versions. The
tool itself must run on the same Go release (it writes the tarballs and
packages with Go's `archive/tar`, `compress/gzip` and nfpm), so `release
build` refuses another Go than the source's `toolchain` line; set
`GOTOOLCHAIN` to the `toolchain` line of the root `go.mod`
(`GOTOOLCHAIN=$(awk '/^toolchain /{print $2}' go.mod)`) if your Go is newer.

## The image archive

An image archive describes its image twice. `docker load` and `docker push`
follow `index.json`, which also names the registry digest; syft reads
`manifest.json`. Docker also accepts many forms of archive and layer, and not
every reader understands them the same way. So `release:rebuild`,
`release:sign`, `release:verify` and `release digest` accept only the form
BuildKit and `docker save` give Halvo's images. They refuse everything else
and name the entry. Every rule holds for the images of Docker 28 and 29:

- **Name:** the file is called `halvo-panel_V_linux_A.tar` or
  `halvod_V_linux_A.tar`. `index.json` and `manifest.json` give the image
  exactly the name `halvo-panel:V-A` or `halvod:V-A`, and the platform is
  `linux/A` everywhere. An archive with the other image's name is refused.
- **Tar**, for the archive and every layer: plain `ustar` or old GNU headers
  of files, directories and symlinks. No PAX or GNU extension (long names,
  extended attributes such as file capabilities, sparse files), no hard link
  and no device. After the end only zero bytes, at most 1 MiB.
- **Archive:** `index.json`, `manifest.json`, `oci-layout` and the blobs they
  lead to, each once. An archive without `index.json` is refused, so the
  rebuild needs Docker with the containerd image store, like the workflow.
- **Documents:** `index.json` names one image index, and that index one
  platform manifest and at most one attestation, which BuildKit writes for
  exactly this manifest. Every descriptor matches its blob in media type, size
  and SHA-256. `manifest.json` lists the same config and layers in the same
  order, and the config has the diff IDs of the layers. A member the tool does
  not know is refused.
- **Layers:** one gzip member each. An entry has a clean relative path, occurs
  once per layer, lies in a directory that already exists and does not change
  the type of an existing path. There are no whiteouts, so a layer only adds
  or replaces.
- **Limits:** 128 blobs, 64 layers, 20,000 layer entries, 512 MiB unpacked and
  256 MiB of file contents in memory. The panel image of `v1.0.0-beta.1` has
  24 blobs, 17 layers, about 1,500 entries and 66 MB unpacked.

A change to the Dockerfile can leave this form: a `HEALTHCHECK` or `VOLUME`, a
step that deletes or moves files of an earlier layer, a hard link, a file
capability, or a path longer than 100 bytes. Then the build itself still
works, but the rebuild refuses the image. Change the Dockerfile, or add the
form to `tools/release/imagearchive.go` with a test and a review of what Docker
does with it.

**Not checked:** what the attestation says. It is BuildKit's provenance
(in-toto statements with the build's materials, parameters and times), differs
in every build and is pushed together with the image. The tool checks only that
it belongs to this image, that no platform selects it, and that it holds one
in-toto statement of BuildKit's provenance type. The creation time and the
build history in the config and the file times in the layers are not compared
either; the history differs between Docker versions. Rely on the cosign
signature and the provenance `release.yml` attests, not on this one.

## The source packages

The images contain programs and libraries from Debian, some of them under the
GPL and the LGPL. `halvo-sources_V.tar` holds their unmodified source packages:

- of the daemon image the one of every Debian package, whatever its license: of
  those whose files the Dockerfile copies (`packages.txt`) and of those in the
  distroless base, which the panel image has, too;
- of the panel image also those of the copied packages under a copyleft license.
  `packaging/image/permissive-sources.txt` names the other sources, with their
  licenses.

`packaging/image-halvod/source-packages.txt` lists every file with its size, its
SHA-256 and its place at [snapshot.debian.org](https://snapshot.debian.org/).

`release build` downloads the files, about 44 MB, into `.cache/source-packages`
and writes the archive. It depends only on the source tree and the commit time, so the
rebuild compares it byte for byte like a package. A release fails if

- a package of `packages.txt` of either image has no source package in the
  list, or not in the version its binary was built from (a rebuild by Debian,
  `+b1`, has the source of the version without it); in the panel image a source
  in `permissive-sources.txt` is no failure;
- a file has another size or SHA-256 than the list, or the `.dsc` of a source
  package names another package, version or set of files;
- the dpkg entry of a package in a built image names a source package that is
  not in the list, or the list has one that neither image needs (`release
  image`, the rebuild and `release:verify`).

`release:verify` takes the files from the archive itself and checks them
against the list, so publishing does not depend on Debian's server.

## The image SBOM

`release.yml` creates `halvo-panel_V_linux_A.spdx.json` and
`halvod_V_linux_A.spdx.json` with syft from the image archives. syft writes a random namespace and the time into the file, so
no rebuild can repeat it, and the rebuild does not run syft. `release:rebuild`
and `release:verify` compare the file with the image archive of the same
architecture instead. They refuse a release unless:

- every image has its SBOM under exactly this name; any other file the
  rebuild lacks is still refused;
- the file matches the size and SHA-256 in the manifest, is at most 8 MiB and
  is exactly one JSON document in SPDX 2.3 without duplicate keys;
- it describes one image, with the digest syft computes from the archive: the
  SHA-256 of a Docker manifest generated from the config and the digest and
  size of every layer. An SBOM of another image fails here. The version and
  the package URL of the image package name the same digest;
- its packages are exactly those in the image, by name, version and package
  URL: the Debian packages in `/var/lib/dpkg/status.d`, the Go modules and the
  standard library in the build information of the Go programs
  (`/usr/bin/halvo`; in the daemon image `/usr/bin/halvod` and restic), and the
  libraries and programs that syft recognizes by their content, with the
  versions in the image's `packages.txt`: `libzstd` and `krb5` in the panel
  image, `util-linux` in the daemon image.

Of the Debian packages in `packaging/image/packages.txt` syft finds only
`libzstd` and `krb5`: that Dockerfile copies files without their dpkg entries.
The full list ships in the image as `/usr/share/doc/halvo/packages.txt`. The
Dockerfile of the daemon image copies the dpkg entries as well, so its SBOM
names every package. The file list, licenses and CPEs of the
SBOM and the qualifiers of its package URLs (`arch`, `distro`, `upstream`) are
not checked.

The digest and the package list follow the syft version in `SYFT_VERSION`. A
test in `tools/release` fails when the workflows change it. Compare the SBOM
of a release candidate with the new version before you update the test.

## The process

### 1. Build (`release.yml`, started by Jonas's tag)

Jonas pushes a signed-off `vV` tag (SemVer only; the guard refuses anything
else). `.github/workflows/release.yml`:

1. **build** (read-only token, no cache): refuses a test build
   (`internal/shared/release/zz_testkeys.go` present or tracked, `GOFLAGS`
   set; D32), refuses a tag without written release notes
   `docs/release/notes/V.md` (`release notes`, see below), runs `go mod
   verify`, fetches and verifies the pinned backup executables (SPEC-0006
   D14), downloads the pinned [source packages](#the-source-packages) and runs
   `task release:build VERSION=V IMAGES=false`.
2. **image** (read-only, one job per architecture on a native runner):
   switches Docker to the containerd image store and builds both images with
   `task release:image`: the panel image from the tarball's `halvo`, the daemon
   image from its `halvod` and the pinned restic of the `.deb` package. It then
   runs the programs in them (`pg_dump`, `pg_restore`; `halvod`, restic, `nft`,
   `nsenter`, `losetup`). Nothing is pushed.
3. **assemble** (read-only): creates the image SBOMs with syft, takes the
   channel index of the newest **published release of the same channel**
   (stable or beta; any `gh` error fails the job) and runs `task
   release:assemble`, which carries its releases forward only if its `.sigs`
   verify with the release keys of the source; writes the unsigned
   `manifest.json` and channel index.
4. **sign** (OIDC token; runs no repository code): signs **every** file
   keyless with cosign (`<file>.sigstore.json`) and adds GitHub artifact
   attestations (SLSA provenance) for all of them.
5. **upload** (the only write token before publish; runs no repository
   code): creates the **draft** (a `-` version is a pre-release, never
   "Latest") and uploads everything, the index as `channel-<channel>.json`.
   The draft's body is an internal signing note; it is never published.

The release notes are written from `docs/release/notes/TEMPLATE.md` and
committed before the tag. `release notes` (and criterion 9 of `task
release:check`) refuses a missing file, a copy that still carries the
template comment or any of its `<…>` placeholders, a copy equal to the
template, a file over 100 KiB (GitHub's release body limit), a first line
other than `# Halvo V` and an empty `## Security` section.

No workflow has a secret other than `GITHUB_TOKEN`. `task lint` checks that
`release.yml` triggers only on `v*` tags, references no other secret (also
not through `toJSON(secrets)`), builds with no tag or Go flag, pins every
action by commit SHA, restores no Go or Node cache, runs the guard step
before every build, grants write permissions only to the jobs above, runs no
repository code in a job with a write or OIDC token except publish and
[daemon-image](#the-daemon-image), pushes images only in these two jobs and
publishes only in publish, always after `release:verify`.
The shared-write guard recognizes the `publish-channel` subcommand in Go
and binary invocations. Direct `gh release` changes to Channels or Latest,
release/asset deletions, and release/asset API writes through `gh`, `curl`
or `wget` are refused; they must go through `publish-channel` under the
global publication lock. Draft creation and version-draft asset uploads
remain in the upload job. Other jobs with a write or OIDC token accept only
the pinned setup, artifact and attestation actions on the allowlist, plus the existing pinned Cosign installer in sign; the separate
ban on checkout and repository code still applies.

The guard matches commands in workflow text. Quoted
or indirect executables such as `"gh"` or `$GH`, variable release tags and
scripts called from run steps still need review. The scan can also reject
safe commands: `gh release create v1 -d` uses a short draft flag it does not
recognize, and `echo publish-channel` contains the guarded token. These
ambiguous forms fail closed.

### 2. Rebuild and sign (Jonas, locally, two contexts)

Step 2 is two commands in two contexts (TASK-0337, S-16 group C review).
`release:rebuild` runs the tag's build code: `pnpm install`, Vite and its
plugins, `go build`. A malicious dependency could plant a trojan `minisign`
earlier in `PATH` (`/opt/homebrew/bin` belongs to the user who installed
Homebrew) or edit shell startup files, and catch the passphrase and the key
the next time that user signs. So `release:rebuild` never runs as the user
that signs, and `release:sign` runs no build code of the tag at all: no
`pnpm`, no `go build` or `go run` of the tagged source, only a
`tools/release` binary built beforehand from the reviewed `main` checkout.

#### Signing user (set up once)

Signing happens only in a **separate macOS user** (or a VM) that does
nothing else. The encrypted disk image with the key is mounted only there. `v1.0.0-beta.1` is the exception: see the [amendment of ADR-0024](decisions/0024-release-signing-own-key-plus-sigstore.md#amendment-2026-12-23-key-and-signing-step-of-v100-beta1).
The steps start from this state: your admin user created
`~/HALVO-RELEASE-KEY.dmg` with
`hdiutil create -size 50m -fs APFS -encryption AES-256 -volname HALVO-RELEASE-KEY ~/HALVO-RELEASE-KEY.dmg`,
and it holds `release-keys/halvo-1.key` and `release-keys/halvo-1.pub`
(key ID `CDE318EA2269FB9C`).

1. Create a **Standard** (not Administrator) user, for example
   `halvo-sign`, in System Settings → Users & Groups. No Apple ID, no mail,
   no browser logins, no Homebrew, no shell customization beyond `PATH`.
2. From your admin account, install `cosign`, `gh` and Go **root-owned**
   outside Homebrew, for example `sudo install -o root -g wheel -m 0755
   cosign gh /usr/local/bin/` from their official release archives (check
   each archive's published checksum first), and Go from the official
   installer (`/usr/local/go`). Install the Command Line Tools
   (`xcode-select --install`): `release:sign` starts
   `/Library/Developer/CommandLineTools/usr/bin/git` itself, never the
   `/usr/bin/git` shim, which runs whatever developer directory
   `xcode-select` or `DEVELOPER_DIR` names.
3. Install `minisign` root-owned from a **verified** source, never from
   Homebrew. `release:sign` reads every library a tool loads
   (`LC_LOAD_DYLIB`, also through other libraries) and refuses any outside
   `/usr/lib` and `/System` (not `/System/Volumes`, the writable data
   volume) that is not root-owned along its whole path, and every `@rpath`
   library. A Homebrew `minisign` loads `libsodium` from `/opt/homebrew`,
   which your admin user owns, so it is refused, and copying it or its
   `libsodium` out of Homebrew does not help: the admin user's Homebrew is
   exactly the context this split assumes may be compromised (TASK-0341).
   Two ways, nothing else:

   **Check the signature in an independent context.** Your admin user
   cannot verify the first `minisign` with a `minisign` it installed
   itself. Check every `.minisig` below on another machine or in a fresh
   Linux VM whose `minisign` comes from the distribution's signed package
   archive (`apt install minisign` on Debian or Ubuntu), never on this Mac
   with Homebrew. The public key of Frank Denis, who signs both minisign
   and libsodium releases, is
   `RWQf6LRCGA9i53mlYecO4IzT51TGPpvWucNSCh1CBM0QTaLn73Y7GFO3`; compare it
   out of band with at least two published copies (minisign's `README.md`
   on GitHub, <https://jedisct1.github.io/minisign/> and libsodium's
   installation guide on <https://doc.libsodium.org/>) before you trust it.
   There run `minisign -Vm FILE -P <key>` and `sha256sum FILE`, and write
   the SHA-256 down. On the Mac, download the same file, copy it into a
   root-owned directory first and compare the hash **of that copy** with
   the system `shasum`, so nothing your admin user runs can swap it after
   the check:

   ```sh
   sudo install -d -o root -g wheel -m 0755 /usr/local/halvo-sign/src
   sudo install -o root -g wheel -m 0644 ~/Downloads/FILE /usr/local/halvo-sign/src/
   /usr/bin/shasum -a 256 /usr/local/halvo-sign/src/FILE   # must equal the hash from the VM
   ```

   - **(a) Official signed release binary.** Download
     `minisign-<version>-macos.zip` and its `.minisig` from
     <https://github.com/jedisct1/minisign/releases>, verify both as above,
     then unpack the root-owned copy and install the binary for your
     architecture:

     ```sh
     cd /usr/local/halvo-sign/src && sudo /usr/bin/unzip -o minisign-<version>-macos.zip
     sudo install -o root -g wheel -m 0755 <unpacked path for arm64 or x86_64>/minisign /usr/local/bin/minisign
     otool -L /usr/local/bin/minisign
     ```

     Use it only if `otool -L` lists nothing outside `/usr/lib` and
     `/System`; otherwise take (b).
   - **(b) Static build from verified source.** Download the minisign
     source tarball `minisign-<version>.tar.gz` (same release page) and
     the libsodium release tarball `libsodium-<version>.tar.gz`
     (<https://download.libsodium.org/libsodium/releases/>), each with its
     `.minisig`, verify both as above, and build **as `halvo-sign`** (no
     Homebrew in its `PATH`, step 4) with the Command Line Tools' compiler
     only; no `cmake`, `pkg-config` or other Homebrew tool takes part:

     ```sh
     mkdir -m 700 ~/build && cd ~/build
     tar -xzf /usr/local/halvo-sign/src/libsodium-<version>.tar.gz
     tar -xzf /usr/local/halvo-sign/src/minisign-<version>.tar.gz
     export CC=/Library/Developer/CommandLineTools/usr/bin/cc
     (cd libsodium-* && ./configure --disable-shared --enable-static --prefix="$HOME/build/sodium" && make -j4 && make install)
     cd minisign-<version> && "$CC" -O2 -I"$HOME/build/sodium/include" -o minisign src/*.c "$HOME/build/sodium/lib/libsodium.a"
     otool -L minisign && /usr/bin/shasum -a 256 minisign
     ```

     Then, from your admin account, install it and compare the hash of the
     installed copy with the one `halvo-sign` printed:

     ```sh
     sudo install -o root -g wheel -m 0755 /Users/halvo-sign/build/minisign-<version>/minisign /usr/local/bin/minisign
     /usr/bin/shasum -a 256 /usr/local/bin/minisign
     ```

   Either way, `otool -L` on the result may list only `/usr/lib` and
   `/System`, and `minisign` sits root-owned in `/usr/local/bin`, which
   the default `-minisign minisign` finds through the signing user's
   `PATH`. Remove `~/build` of `halvo-sign` afterwards.
4. Keep the signing user's `PATH` at the macOS default
   (`/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin`) plus `/usr/local/go/bin`
   **after** `/usr/bin`. `release:sign` refuses a `PATH` whose entries ahead
   of `/usr/bin`, `/bin`, `/usr/sbin` and `/sbin` are not root-owned or are
   group or world writable (`/opt/homebrew/bin`, `~/bin`), and it refuses
   any `DYLD_*` or `LD_*` variable. The tools it starts get a fixed `PATH`
   (`/usr/bin:/bin:/usr/sbin:/sbin`) and only `HOME`, `USER`, `LOGNAME`,
   `TMPDIR`, `LANG`, `LC_*`, `TERM`, `GH_TOKEN`, `GH_HOST` and
   `GH_CONFIG_DIR` of its environment.
5. Give the signing user its own clone, used only for `git` and for building
   `tools/release`: `git clone https://github.com/halvo-dev/halvo ~/halvo`.
   Never run `pnpm`, `task build` or `release:rebuild` in it.
   `release:sign` refuses to run when its binary or its working directory
   lies in the rebuild tree or in a checkout with `node_modules`.
6. Hand the key image to the signing user. In **your admin user's**
   terminal:

   ```sh
   sudo cp ~/HALVO-RELEASE-KEY.dmg /Users/halvo-sign/HALVO-RELEASE-KEY.dmg
   sudo chown halvo-sign:staff /Users/halvo-sign/HALVO-RELEASE-KEY.dmg
   sudo chmod 600 /Users/halvo-sign/HALVO-RELEASE-KEY.dmg
   ```

   Then, **logged in as `halvo-sign`** (see 2b for how), create the mount
   point and attach the image once:

   ```sh
   mkdir -m 700 ~/halvo-key
   hdiutil attach -owners on -nobrowse -mountpoint ~/halvo-key ~/HALVO-RELEASE-KEY.dmg
   ```

   `-owners on` keeps the file owners on the volume, and the key files
   still belong to your admin user (they were created there with
   `umask 077`), so `halvo-sign` cannot read them yet. While the image is
   attached, switch back to your admin user and hand them over once:

   ```sh
   sudo chown -R halvo-sign:staff /Users/halvo-sign/halvo-key/release-keys
   ```

   Back as `halvo-sign`, check with `ls -l ~/halvo-key/release-keys` and
   detach with `hdiutil detach ~/halvo-key`. From then on, the key is
   `~/halvo-key/release-keys/halvo-1.key` and the public key
   `~/halvo-key/release-keys/halvo-1.pub`.

   Alternative without the `chown`: attach with `-owners off`. macOS then
   shows every file on the volume as owned by the user who attached it and
   ignores the owners stored there. That works at once, but the volume's
   own permissions no longer protect anything: whoever can reach the mount
   point can read the files. It stays inside `halvo-sign`'s `0700` home,
   which then is the only barrier; `-owners on` with the one-time `chown`
   keeps both.

   **New images** (a second key, a replacement): create them as
   `halvo-sign` directly, so its files belong to that user from the start:
   `hdiutil create -size 50m -fs APFS -encryption AES-256 -volname
   HALVO-RELEASE-KEY ~/HALVO-RELEASE-KEY.dmg`.
7. **Your decision:** remove `~/HALVO-RELEASE-KEY.dmg` from your admin user's
   home afterwards (`rm ~/HALVO-RELEASE-KEY.dmg`), once the backups of
   [release keys §2](release/release-keys.md#2-store-and-verify-recovery)
   exist. The image is encrypted, but every program your admin user runs
   (Homebrew, `pnpm`, the rebuild) can copy it and try passphrases offline,
   and if you ever attach it there, catch the passphrase. Keeping it is a
   convenient extra copy; removing it shrinks the exposure to the signing
   user and the offline backups. Jonas decides; no agent deletes it.
8. Give `gh` its own GitHub login **in the signing user only**
   (TASK-0341). `release:sign` runs `gh release view`, `gh release
   download` and, with `-upload`, `gh release upload` as `halvo-sign`; it
   never sees your admin user's `gh` login, and must not. Create a
   **fine-grained personal access token** on github.com (Settings →
   Developer settings → Fine-grained tokens):
   - resource owner `halvo-dev`, repository access **only**
     `halvo-dev/halvo`;
   - repository permissions: **Contents: Read and write** and the
     mandatory Metadata: Read; nothing else (no Actions, Workflows,
     Administration, Secrets or Environments);
   - a short expiry (for example 7 days), renewed for each release.

   Contents: Read is not enough for signing at all: GitHub shows **draft**
   releases only to tokens with push access, and `release:sign` refuses
   anything but a draft. Write is the same permission `-upload` needs, so
   there is no separate read-only token. If you upload the `.sigs` files
   from another account instead (the printed `gh release upload` command),
   the token still needs Contents: Read and write to see the draft.

   Logged in as `halvo-sign` (fast user switching, 2b), store it in that
   user's login keychain and nowhere else:

   ```sh
   /usr/local/bin/gh auth login --hostname github.com --git-protocol https
   # "Paste an authentication token": paste the token, nothing is echoed
   /usr/local/bin/gh auth status   # must say: Logged in ... (keyring)
   ```

   `gh` keeps the token in the macOS keychain of `halvo-sign`; never pass
   `--insecure-storage`, which writes it to `~/.config/gh/hosts.yml`. Do
   not put `GH_TOKEN` into a shell startup file, a `.env` file or the
   admin user's environment. If you prefer `GH_TOKEN`, set it only in the
   signing terminal for one run, read from that user's keychain
   (`GH_TOKEN=$(security find-generic-password -a halvo-sign -s
   halvo-gh-token -w) ~/halvo-release sign …`, after storing it once with
   `security add-generic-password -a halvo-sign -s halvo-gh-token -w`).
   Revoke the token on github.com when the release is published or if the
   signing user is ever in doubt.

#### 2a. Rebuild (not as the signing user)

Run the rebuild as your normal user, better in a throwaway VM or container
(it needs Go, Node, pnpm, network for the backup executables and Docker with
the [containerd image store](#the-image-archive) for the images). It never reads a secret key.

```sh
task release:rebuild RELEASE_VERSION=V REPO=<owner>/<repo> \
  PUBKEYS=/path/halvo.pub[,/path/halvo-2.pub] \
  REPORT=/Users/Shared/halvo-V-rebuild.json
```

(`RELEASE_VERSION`, not `VERSION`: `Taskfile.yml`'s own `VERSION` would
shadow it.) `tools/release rebuild`:

1. refuses unless `vV` is still a **draft**, downloads every asset (`gh`);
2. checks the manifest (product, version, channel), that the index lists
   exactly this manifest's SHA-256 as latest and is fresh, every artifact's
   size and SHA-256, and that the draft holds no file the manifest does not
   list; it keeps the checked manifest and index **in memory** from here on;
3. checks the cosign identity of every file: issuer
   `https://token.actions.githubusercontent.com`, identity
   `https://github.com/<owner>/<repo>/.github/workflows/release.yml@refs/tags/vV`;
4. creates a fresh `git worktree` at the tag (or takes `-src`, which must be
   a clean checkout at the tag's commit), fetches and verifies the pinned
   backup executables and **rebuilds the whole release**: the SPA, `halvo`
   and `halvod` for every architecture, the tarballs, SBOMs, every `.deb`,
   the install scripts and, with Docker, the images of both architectures, with the tag's
   commit time as `SOURCE_DATE_EPOCH` (the environment is ignored);
5. **refuses any difference** (D32): the manifest header (version, channel,
   release time, `min_upgrade_from`, contract version, changelog), the
   artifact list, every byte of every tarball, `.deb` (control file,
   maintainer scripts, units, every data file), SBOM and script, and for each
   image the config (entrypoint, command, user, environment, labels) and the
   whole flattened file system (path, type, mode including setuid bits,
   owner, link target, content). Image layers themselves are not
   byte-reproducible, so they are compared by what they contain; an archive
   in [another form](#the-image-archive) is refused before that. The SBOM of
   each image is checked [against the image](#the-image-sbom);
6. builds both binaries from the tag for this machine and refuses unless
   `halvo version --json` and `halvod version --json` report exactly the key
   IDs of `PUBKEYS` and no test keys (D32);
7. writes the **rebuild report** (JSON, public facts only): version,
   repository, the tag's commit, the rebuild tree, `SOURCE_DATE_EPOCH`, the
   SHA-256 of manifest, index and advisory list, every artifact's SHA-256,
   the rebuilt binaries' SHA-256, the image digests and the key IDs.

Hand the report to the signing user (for example through `/Users/Shared`).

#### 2b. Sign (the signing user)

Log in as `halvo-sign` through **fast user switching** (the menu bar's
user menu or Control Center) or the **login window**. Never use `su`,
`sudo -u halvo-sign`, `login` or `ssh` from your normal user's terminal:
the key image's and minisign's passphrases would then be typed into a
terminal, shell and session your normal user controls, which is exactly
what the split protects against.

**Before** attaching the key image, build the release tool from the
reviewed `main` commit (the binary is `~/halvo-release`); the Go release
is the `go` line of `tools/release/go.mod`:

```sh
cd ~/halvo && git fetch --tags origin && git checkout --detach <reviewed main commit>
cd tools/release && CGO_ENABLED=0 GOFLAGS=-mod=readonly \
  GOTOOLCHAIN="go$(awk '/^go /{print $2}' go.mod)" \
  go build -trimpath -o ~/halvo-release .
codesign --force -s - -o runtime ~/halvo-release
```

The ad hoc signature with the hardened runtime (`-o runtime`) makes
`dyld` ignore `DYLD_*` variables for `~/halvo-release` itself, before
any of its own code runs; `release:sign` also refuses them, but only once
it has started (TASK-0341). Sign it again after every rebuild of the
binary.

Then attach the key image inside the signing user's home, sign with the
binary directly (no `task`, no Homebrew), and detach:

```sh
hdiutil attach -owners on -nobrowse -mountpoint ~/halvo-key ~/HALVO-RELEASE-KEY.dmg
cd ~/halvo/tools/release
~/halvo-release sign -version V -repo <owner>/<repo> \
  -pubkeys ~/halvo-key/release-keys/halvo-1.pub \
  -seckey ~/halvo-key/release-keys/halvo-1.key \
  -report /Users/Shared/halvo-V-rebuild.json -repo-dir ../..
hdiutil detach ~/halvo-key
```

Add `,~/halvo-key/release-keys/halvo-2.pub` to
`-pubkeys` once the second slot exists. `task release:sign BIN=… RELEASE_VERSION=…`
from the main checkout runs the same command and is optional. `tools/release sign`:

1. refuses to run as root, refuses an unsafe `PATH` and `DYLD_*`/`LD_*`
   variables (above), and refuses when its own binary or the working
   directory lies in the report's rebuild tree or
   in a checkout with `node_modules`;
2. resolves `gh`, `cosign`, `git` and `minisign` to absolute paths, requires
   each file, every directory above it and every library it loads (step 3
   of the setup) to be root-owned and not group or world writable, refuses
   the `/usr/bin/git` shim, and records their SHA-256; before **every** start (for
   `minisign` right before each signature) it hashes the file again and
   refuses a changed one; they run with
   `PATH=/usr/bin:/bin:/usr/sbin:/sbin`;
3. downloads and checks the draft and every cosign identity itself, exactly
   as steps 1 to 3 of the rebuild;
4. refuses unless the report names exactly what it checked: version,
   repository, the tag's commit and commit time (read from the clone with
   `git`; nothing is checked out or built), the SHA-256 of the in-memory
   manifest, index and advisory list, every artifact, and the production
   key IDs of `PUBKEYS`; it reads every `halvo`/`halvod` in the draft
   (tarballs, `.deb` packages, images) **without running it** and refuses
   unless their SHA-256 equal the report's and their build information is a
   release build (no build tags, so no `halvo_testkeys`; no cgo; trimmed;
   the tag's Go release);
5. prints a summary (binary hashes, every artifact, the image digests,
   every release the channel index lists) and asks Jonas to type the version;
6. writes the in-memory manifest and index into a fresh `0700` directory,
   runs `minisign -S` on them (prehashed; the key ID must be a production key
   ID), refuses if a file changed while it was signed, writes the `.sigs`
   documents and verifies them with Halvo's own verifier.

It prints the `gh release upload` command for the `.sigs` files (or runs it
with `-upload`: `~/halvo-release sign … -upload`). For a release signed by
both keys during a rotation, run it once per secret key with the same
`-work` directory: the entries are merged.

What remains: the rebuild report is as trustworthy as the context that
wrote it. A compromised rebuild context cannot make `release:sign` sign
anything but the bytes `release.yml` at the tag produced (cosign), nor a
test key build, but it could claim a reproduction that did not happen;
rebuild in a fresh VM or container when in doubt. Keep the minisign secret
key password-protected (never `minisign -G -W`) or on a hardware token and
enter the password only at minisign's prompt in step 6.

### 3. Publish (protected environment)

Jonas starts the **publish** job, which runs in the GitHub environment
`release` with Jonas as required reviewer. Its job-level concurrency group
`release-shared-publication` is shared by every tag and both channels, with
`cancel-in-progress: false`. The lock covers all reads of published state,
the Latest decision, both halves of each upload and their readback. Builds,
assembly and offline signing may run in parallel. GitHub does not promise
FIFO ordering and may replace a pending job; re-run a displaced publication
if needed. Each job must still pass the monotonicity checks after acquiring
the lock.

It downloads the signed draft into
the download host layout and runs `task release:verify VERSION=V`, which
refuses unless:

- the source of the tag has production keys (`release_keys_missing`
  otherwise; slot 1 is `CDE318EA2269FB9C`, see
  [release keys](release/release-keys.md#provisioned-public-keys)), so every
  signed file needs a signature by such a key, and the tool is no test key
  build;
- index and manifest verify exactly as clients verify them, with the keys of
  the **tagged** source;
- every artifact matches its size and SHA-256 and no unlisted file lies next
  to them;
- `halvo`/`halvod` in the tarballs are release builds (no `-tags`, so neither
  `halvo_testkeys` nor `halvo_e2e`; no cgo; trimmed; the pinned Go), and the
  runnable ones report the source's key IDs and no test keys;
- repackaging those binaries with the tagged source's `packaging/`, its
  install scripts and the freshly fetched pinned backup executables
  reproduces every tarball, `.deb`, SBOM and script **byte for byte**, and
  every image has an SBOM that [describes it](#the-image-sbom);
- every image runs the tarball's `halvo` or `halvod` with the expected config,
  holds the source's notice files, the daemon image also the pinned restic, and
  no setuid or setgid file (the full file system
  comparison happened in step 2a, before Jonas signed the archive's SHA-256).

Then it pushes each panel image from its signed archive with the containerd
image store, so the registry receives exactly the archive's blobs, and
**refuses unless the pushed digest equals the digest the signed archive's
`index.json` names** (`release digest`; D14: the registry digest is bound to
the signed manifest through the archive's SHA-256). It creates the
multi-architecture tag, signs it and its children keyless with cosign
(`--recursive`), attests its provenance in the registry, downloads the draft
once more and refuses if any asset differs from the verified files. The image
repository is `vars.HALVO_IMAGE_REPOSITORY` (`ghcr.io/<owner>/halvo-panel`; the
script accepts no other name). The daemon image follows
[in a job of its own](#the-daemon-image). Then `release publish-channel -notes
docs/release/notes/V.md`, still under the job's global lock. `-notes` is
required; the command validates the file like `release notes` before any
`gh` call and refuses to run without it:

1. Downloads the current channel index and advisory list with their `.sigs`
   from the fixed pre-release `channels`. Transport errors, incomplete pairs
   and invalid signatures fail the job before shared state changes. A
   successful release/asset listing must prove absence before the first
   publication. The command refuses release listings at its 1,000-entry
   limit rather than deciding from incomplete state.
2. Verifies candidates with the tagged source's release keys and client
   checks. The index must have a later `issued_at`, retain every published
   release and its manifest hash, and keep `latest` at least as high as every
   published version. Identical index bytes are kept. Older indexes and
   equal timestamps with different bytes are refused. Advisories are uploaded
   only with a strictly later `issued_at`; older lists and equal timestamps
   (including different content) keep the published pair. Authenticated,
   structurally valid but expired current documents retain their timestamp
   and history for these comparisons.
3. Decides GitHub's Latest by SemVer and publishes the version release,
   replacing the draft body with the release notes file in the same `gh
   release edit` that undrafts it. A beta or older stable backport never
   takes Latest from a newer stable.
4. Uploads the selected channel pair, then the selected advisory pair, each
   in the order **data, then `.sigs`**. After each pair, downloads both files
   again, compares them byte for byte with the selected pair and verifies
   the signature. Kept pairs are also downloaded and checked again. Any
   upload or readback failure stops the job and prints repair instructions.
5. Uploads `install.sh` and `node.sh` with their `.sigs` and `.minisig`,
   unless a newer version of either channel is published, and checks them
   again after the download. When only this step fails, the release and its
   index are already public; run the job again. If the job can no longer
   pass (the index was re-issued since), see
   [Repairing the channel scripts](#repairing-the-channel-scripts).

The shared assets are `<channel>.json`, `advisories-runtime.json`, their
`.sigs`, and the two scripts with their signatures, where
`get.halvo.dev/channels/` and `/advisories/` redirect (ADR-0041). The
release's own files are already the assets of release `vV`, which
`get.halvo.dev/releases/V/` redirects to; the short addresses
`get.halvo.dev/install.sh` and `node.sh` come from the release GitHub marks
"Latest" (the newest stable).

An older signed draft can become stale while waiting for approval. Publishing
a v1.1.0 draft after v1.2.0 therefore fails before changing Latest or either
shared pair. Jonas must build a fresh index from the current published
history, include the backport without lowering `latest`, issue it with a
later timestamp and sign it again offline. Replacing only the timestamp or
retrying the old signatures cannot pass verification. Use the index
re-issuing procedure below; the draft's index and signatures must match that
fresh index before retrying verification and publication.

### The daemon image

The job **daemon-image** starts after the publish job and pushes the daemon
image to `vars.HALVO_DAEMON_IMAGE_REPOSITORY`. It downloads the published
release, runs `task release:verify` again and then does what publish does with
the panel image: the signed archives, the comparison of the digests, the
multi-architecture tag, the cosign signature and the provenance. `task lint`
refuses a workflow in which its steps differ from those of publish, and every
key or variable of the two jobs that it does not know.

The push script accepts only a repository with the name of its image, here
`ghcr.io/<owner>/halvod`, so a wrong variable cannot replace the tags of the
panel image.

The job follows the publication so that it cannot hold back the panel:

- **The variable is not set:** a notice in the publish job, and this job is
  skipped. The release is complete, with the signed archives and SBOMs of the
  daemon image.
- **The push fails:** the release, its index and the panel image are already
  public, and only this job is red. If the cause was outside the workflow, for
  example the package belongs to another repository, correct it and choose
  **Re-run failed jobs**. This works also after a newer release or a newer
  channel index, because the job reads only the files of its own release, until
  the index in it expires (at most 30 days).

Set the variable, and check its value, **before you push the tag**.
[GitHub's page on re-runs](https://docs.github.com/en/actions/how-tos/manage-workflow-runs/re-run-workflows-and-jobs)
does not say whether a re-run reads a variable that was changed after the
first attempt, so what follows is worth a try, but no promise:

- **The value was wrong:** correct it and choose **Re-run failed jobs**. An old
  value does no harm, because the push script refuses it again.
- **The variable was missing:** a skipped job is no failed job, so **Re-run
  failed jobs** leaves it out. Set the variable and re-run the job **publish**:
  GitHub then also runs the jobs that depend on it. Jonas has to approve
  publish again, and it passes only while the channel index of this release is
  still the newest.

If that does not work, the daemon image of this version stays out of the
registry, and the next release pushes its own. Do not push it by hand: it would
lack the signature and the provenance of the workflow. The signed archives in
the release can still be loaded with `docker load`.

The job has no environment and asks for no second approval: it cannot start
before the approved publish job has succeeded.

A new package on GHCR is private. After the first push, make it public in the
settings of the package, or nobody else can pull the image.

### Repairing the channel scripts

Use this when `channels/install.sh` or `channels/node.sh` does not match its
signatures and the publish job of that release cannot run again. Make sure
that no publish job runs meanwhile. `V` is the newest published version of
either channel, `KEY` the public release key:

```sh
mkdir repair-scripts
gh release download "v$V" --repo halvo-dev/halvo --dir repair-scripts \
  --pattern install.sh --pattern install.sh.sigs --pattern install.sh.minisig \
  --pattern node.sh --pattern node.sh.sigs --pattern node.sh.minisig
minisign -Vm repair-scripts/install.sh -P "$KEY" &&
minisign -Vm repair-scripts/node.sh -P "$KEY" &&
gh release upload channels --repo halvo-dev/halvo --clobber -- repair-scripts/*
```

### Repairing an interrupted publication

GitHub cannot replace two assets atomically. Between the data and signature
uploads, clients may see a mismatched pair; they refuse it and keep their
last verified state. A successful job leaves a matching, verified pair. A
failed job may leave one half uploaded, even when the network reported an
error before acknowledging the write.

Jonas must prevent other publication jobs from running during repair: stop
queued publishers and keep the repository's publication workflow disabled
until the repair is verified, or perform the repair inside a job holding
`release-shared-publication`. Do not run repair uploads alongside a publisher.
Review which releases are already public and recover the newest intended,
matching signed pair. Never restore an older index or advisory list over a
newer one.

For a failed upload/readback, the command keeps both signed files in its
printed `dist/publication-repair-*` directory and prints exact repair commands.
The failed workflow saves those public metadata files as the
`publication-repair-vV` artifact for seven days. Download that artifact and
adjust the printed paths to its local directory. If the artifact is gone,
recover the same signed pair from the verified draft; if failure happened
before any upload, recover the last verified published pair instead. For
example, with the reviewed files in `repair/`:

```sh
gh release upload channels --repo halvo-dev/halvo --clobber -- repair/stable.json
gh release upload channels --repo halvo-dev/halvo --clobber -- repair/stable.json.sigs
```

Use the same order for `advisories-runtime.json` and `.sigs` if affected.
Retry the protected publish job with those candidates: `publish-channel`
must download, compare and verify both pairs successfully, including pairs
it keeps. Verify the public download with `release:verify:published` below
before enabling queued publications. An invalid existing pair is never
silently treated as absent or overwritten by an ordinary publish.

To check what clients actually receive, run the same gate on a download
through the host (or straight from the GitHub assets):

```sh
task release:verify:published RELEASE_VERSION=V [FROM=https://get.halvo.dev|github:halvo-dev/halvo] [DIR=dist/published]
```

Included release tasks use `RELEASE_VERSION` because the root Taskfile's
dynamic `VERSION` shadows a CLI `VERSION` in included tasks. Omitting
`RELEASE_VERSION` from `release:verify:published` fails before downloading.

Clients follow at most three https redirects, only to `github.com`,
`objects.githubusercontent.com` and `release-assets.githubusercontent.com`
(`safehttp.NewRelease`, the installers' `fetch`); the minisign signatures
stay the trust root.

For Compose users the image's trust chain is therefore: the minisign-signed
manifest lists the archive's SHA-256, the archive names the per-architecture
digest, and the registry serves exactly that digest; `release verify` and
`release sign` print the digests. The digest is not yet a manifest field of
its own (D1's schema; a SPEC-0012 D14 follow-up).

### Repository prerequisites (check before the first release)

The gate depends on settings the workflow cannot check:

- a tag ruleset that lets only Jonas create, update or delete `v*` tags (the
  run uses the tag's own `release.yml`);
- environment `release` with Jonas as required reviewer, deployments limited
  to `v*` tags;
- "Allow GitHub Actions to create and approve pull requests" off;
- the access of the GHCR packages limited to this repository's `release.yml`;
- `HALVO_IMAGE_REPOSITORY` set to `ghcr.io/<owner>/halvo-panel`, only once
  Jonas has decided the owner;
- `HALVO_DAEMON_IMAGE_REPOSITORY` likewise set to `ghcr.io/<owner>/halvod` for
  [the daemon image](#the-daemon-image), before the tag is pushed;
- `get.halvo.dev` set up as in [release/get-halvo-dev.md](release/get-halvo-dev.md),
  and the tag `channels` not blocked by the `v*` tag ruleset;
- the protection of `main` recorded in
  [release/branch-protection.md](release/branch-protection.md), checked
  read-only with `cd tools/release && go run . protection`.

### Re-pinning the image bases

The panel image freezes the `pg_dump` closure (glibc, OpenSSL, …) of the
pinned PostgreSQL image. For a Debian security update or a PostgreSQL minor:
pick a new `postgres:18.x-trixie` digest (ADR-0039 cooldown), update
`packaging/image/Dockerfile` and `packaging/image/packages.txt` (the build
prints the difference and refuses until they agree), update the package
table and the source pointers in `docs/licenses.md` and
`packaging/image/third-party-sources.txt`, and get the license list
re-approved if a package or license changed. The distroless digest is
re-pinned the same way, in the Dockerfiles of both images (a test in
`tools/release` keeps them equal).

The daemon image takes `nft`, `nsenter`, `losetup` and their libraries from
Debian. Pick a new `debian:trixie-slim` digest and a time stamp of
[snapshot.debian.org](https://snapshot.debian.org/) (`day` in
`packaging/image-halvod/Dockerfile`) that is not older than that image. Then
update `packages.txt` and `third-party-sources.txt` in the same directory and
the table in `docs/licenses.md`, as above. The snapshot never changes, so a
rebuild of an old tag still finds the same packages.

If the panel image gets a package with a source under another permissive
license, add it to `packaging/image/permissive-sources.txt` and to the table in
`docs/licenses.md`.

After any of these changes, also after a new distroless digest, write the list
of the [source packages](#the-source-packages) again (needs Docker):

```sh
packaging/image-halvod/source-packages.sh > /tmp/source-packages.txt
mv /tmp/source-packages.txt packaging/image-halvod/source-packages.txt
```

It ends with an error if the snapshot does not have the source of a package in
the distroless base; take a later snapshot then.

### Re-issuing the channel index

An index is valid for at most 30 days (D2). Before it expires:

```sh
cd tools/release
go run . index -dir ../../dist -version <latest> -previous <current channel index>
```

then sign the new `channels/<channel>.json` with minisign as the signing user
(step 2b's setup) and
publish it with its `.sigs`.

## Verifying a release yourself

Clients verify minisign signatures automatically. To check by hand:

```sh
# minisign (the trust root, D3): the .sigs JSON holds the signature lines;
# rebuild a .minisig file from one entry and verify.
minisign -Vm manifest.json -x manifest.json.minisig -P <public key>

# Sigstore provenance (D5), optional; release.yml signs with cosign 3, so use 3 or newer:
cosign verify-blob --bundle halvo_V_linux_amd64.tar.gz.sigstore.json \
  --certificate-identity https://github.com/<owner>/<repo>/.github/workflows/release.yml@refs/tags/vV \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  halvo_V_linux_amd64.tar.gz
gh attestation verify halvo_V_linux_amd64.tar.gz --repo <owner>/<repo>
```

### Verify an image

The images in the registry have a signature of `release.yml` at the tag of
their version. The digest is the one that `docker buildx imagetools inspect
<image>:V` prints. Check it before you pin it; `<image>` is
`ghcr.io/halvo-dev/halvo-panel` or `ghcr.io/halvo-dev/halvod`:

```sh
cosign verify \
  --certificate-identity https://github.com/halvo-dev/halvo/.github/workflows/release.yml@refs/tags/vV \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  <image>@sha256:<digest>
```

The signed manifest does not name this digest. It lists the SHA-256 of the
image archives, whose `index.json` holds the digest of each architecture.

## Test builds (D25, D32)

A test job that needs signed artifacts generates a throwaway minisign key
pair, writes `internal/shared/release/zz_testkeys.go` with

```sh
cd tools/release && go run . testkeys <test key>.pub
```

and builds with `-tags halvo_testkeys`. The file is git-ignored, the private
key never leaves the job, `release.yml` refuses when the file exists, and
`release:sign` and `release:verify` refuse binaries that report test keys or
were built with any tag.

## Local commands

| Task | Use |
|---|---|
| `task release:build VERSION=V [ARCHES=amd64] [IMAGES=false]` | everything of step 1 locally into `dist/`, unsigned; needs pnpm, Docker for the images and network for the backup executables |
| `task release:image VERSION=V ARCH=A` | the images of one architecture from `dist/`; needs the build of both programs and the `.deb` packages there |
| `task release:assemble VERSION=V [PREVIOUS=index.json]` | manifest and index of `dist/releases/V` |
| `go -C tools/release run . notes -version V` | step 1's release-notes gate on `docs/release/notes/V.md` |
| `task release:rebuild RELEASE_VERSION=V REPO=… PUBKEYS=… [REPORT=…]` | step 2a (never as the signing user; runs the tag's build code) |
| `task release:sign BIN=… RELEASE_VERSION=V REPO=… PUBKEYS=… SECKEY=… REPORT=…` | optional wrapper of step 2b's direct `~/halvo-release sign …` (Jonas only, as the signing user; runs no build code) |
| `task release:verify VERSION=V [DIR=dist]` | step 3's gate (fetches the pinned backup executables) |
| `task release:verify:published RELEASE_VERSION=V [FROM=…] [DIR=dist/published]` | the same gate on a published release downloaded through `get.halvo.dev` (ADR-0041) |

The tool lives in `tools/release`, a separate Go module (SPEC-0012 D37) whose
dependencies and licenses are listed in `docs/licenses.md`.
