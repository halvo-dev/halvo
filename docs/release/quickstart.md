# Release quickstart

A normal release, from a green `main` to an update on a running panel.
Each step links to its section in [Releasing Halvo](../release.md) for the
details and the reasons.

Releases are semi-automatic (decision of 2026-12-06). CI builds a
candidate on every push to `main`. Only Jonas tags, signs and approves
publishing (ADR-0024). An admin starts every panel and node update, and
nothing installs unattended.

Jonas works in two macOS users. His normal user runs the tag's build
code and every check: the rebuild, the publish gate and the checks after
publishing. The signing user `halvo-sign` stores its GitHub token, builds
the `tools/release` binary from the reviewed `main` commit in its own
clone, signs and uploads the signatures; it never runs `pnpm`, the
rebuild or other build code of the tag. Every step below names the user.

`V` below is the version without the leading `v`, for example `1.2.3` for
the tag `v1.2.3`.

## Once before the first release

1. The repository split is done and `halvo-dev/halvo` is public:
   [Before the first release](get-halvo-dev.md#before-the-first-release),
   item 1.
2. Normal user: protect `main` as described in
   [Public repository: protect `main`](../dev/public-repository.md#when-jonas-runs-it).

   ```sh
   scripts/split/branch-protection.sh --repo halvo-dev/halvo
   scripts/split/branch-protection.sh --repo halvo-dev/halvo --apply
   (cd tools/release && go run . protection --repo halvo-dev/halvo)
   ```

3. Normal user: apply the release settings with
   [`scripts/split/release-settings.sh`](../../scripts/split/release-settings.sh). It sets the environment `release`
   with Jonas as required reviewer, the `v*` tag ruleset, Actions not
   allowed to approve pull requests and the variable
   `HALVO_IMAGE_REPOSITORY`. That variable is required before the first
   publish: without a `ghcr.io` repository in it, the publish job stops
   before it pushes anything. Run the script without `--apply` first; it
   then only prints the requests. Afterwards limit the GHCR package to
   this repository's workflow by hand, as the script prints at the end.
   The settings are listed in
   [Repository prerequisites](../release.md#repository-prerequisites-check-before-the-first-release).

   ```sh
   scripts/split/release-settings.sh --repo halvo-dev/halvo --reviewer <login> \
     --image-repository ghcr.io/<owner>/<name>
   scripts/split/release-settings.sh --repo halvo-dev/halvo --reviewer <login> \
     --image-repository ghcr.io/<owner>/<name> --apply
   ```

4. Set up the signing user `halvo-sign` with root-owned tools, its own
   clone and the key image:
   [Signing user (set up once)](../release.md#signing-user-set-up-once),
   steps 1 to 7. Its GitHub token is created for each release (step 4
   below).
5. Normal user: check that `get.halvo.dev` answers as expected with the
   [check list](get-halvo-dev.md#check-list).

## Every release

1. Normal user: wait for a green candidate run on `main`. The workflow
   [`.github/workflows/release-candidate.yml`](../../.github/workflows/release-candidate.yml) runs on every push to `main`
   and builds an unsigned candidate with the same build, image and
   assemble jobs as
   [1. Build](../release.md#1-build-releaseyml-started-by-jonass-tag).
   Its run on the commit you want to release must be green. A run that
   ended as `cancelled` was superseded by a later push to `main`: start it
   again with `gh run rerun <run id>`, which nothing cancels. A candidate
   is never installable.
2. Normal user: Jonas pushes a signed-off tag `vV` on that commit:
   `vX.Y.Z` for the `stable` channel, `vX.Y.Z-rc.N` for `beta` (any
   version with a `-` is a pre-release). SemVer only; the guard refuses
   anything else. The tag starts `release.yml`:
   [1. Build](../release.md#1-build-releaseyml-started-by-jonass-tag).
3. Wait for the draft release `vV`. The build, image and assemble jobs
   build it, the sign job signs every file keyless with cosign (Sigstore
   provenance, not the minisign release signature), and the upload job
   creates the draft. The publish job then waits for Jonas's approval;
   leave it waiting. Details:
   [1. Build](../release.md#1-build-releaseyml-started-by-jonass-tag).
4. On github.com: create a fresh fine-grained token for `halvo-sign`.
   Resource owner `halvo-dev`, repository access only `halvo-dev/halvo`,
   Contents: Read and write plus the mandatory Metadata: Read, nothing
   else, and a short expiry (for example 7 days). `release:sign` needs
   write access to see the draft at all. Then log in as `halvo-sign`
   through fast user switching (never `su`, `sudo -u` or `ssh`) and store
   the token in that user's keychain:
   [Signing user (set up once)](../release.md#signing-user-set-up-once),
   step 8.

   ```sh
   /usr/local/bin/gh auth login --hostname github.com --git-protocol https
   # "Paste an authentication token": paste the token, nothing is echoed
   /usr/local/bin/gh auth status   # must say: Logged in ... (keyring)
   ```

5. Normal user, never `halvo-sign`: rebuild, preferably in a throwaway VM
   or container:
   [2a. Rebuild](../release.md#2a-rebuild-not-as-the-signing-user).

   ```sh
   task release:rebuild RELEASE_VERSION=V REPO=halvo-dev/halvo \
     PUBKEYS=/path/halvo.pub \
     REPORT=/Users/Shared/halvo-V-rebuild.json
   ```

6. Signing user: switch to `halvo-sign` through fast user switching or
   the login window, never `su`, `sudo -u` or `ssh`. Build the tool from
   the reviewed `main` commit before you attach the key image, then sign:
   [2b. Sign](../release.md#2b-sign-the-signing-user).

   ```sh
   cd ~/halvo && git fetch --tags origin && git checkout --detach <reviewed main commit>
   cd tools/release && CGO_ENABLED=0 GOFLAGS=-mod=readonly \
     GOTOOLCHAIN="go$(awk '/^go /{print $2}' go.mod)" \
     go build -trimpath -o ~/halvo-release .
   codesign --force -s - -o runtime ~/halvo-release

   hdiutil attach -owners on -nobrowse -mountpoint ~/halvo-key ~/HALVO-RELEASE-KEY.dmg
   cd ~/halvo/tools/release
   ~/halvo-release sign -version V -repo halvo-dev/halvo \
     -pubkeys ~/halvo-key/release-keys/halvo-1.pub \
     -seckey ~/halvo-key/release-keys/halvo-1.key \
     -report /Users/Shared/halvo-V-rebuild.json -repo-dir ../..
   hdiutil detach ~/halvo-key
   ```

   Read the summary, then type the version when asked. Enter the key
   password only at minisign's prompt.
7. Signing user: upload the signatures. Run the `gh release upload`
   command that `sign` prints, or add `-upload` to the `sign` command in
   step 6:
   [2b. Sign](../release.md#2b-sign-the-signing-user). Then switch back
   to the normal user.
8. Normal user, in the browser: approve the `release` environment in the
   waiting run of `release.yml`. The publish job verifies the draft,
   pushes the panel images and publishes the channel index:
   [3. Publish](../release.md#3-publish-protected-environment). If it
   fails during an upload, follow
   [Repairing an interrupted publication](../release.md#repairing-an-interrupted-publication).
9. Normal user: check what clients receive. `<channel>` is `stable` for
   `vX.Y.Z` and `beta` for a pre-release. The publish gate on the
   download builds and runs repository code, so never run it as
   `halvo-sign`. More checks are in the
   [check list](get-halvo-dev.md#check-list) and in
   [Repairing an interrupted publication](../release.md#repairing-an-interrupted-publication).

   ```sh
   curl -fsSL --proto '=https' --proto-redir '=https' --max-redirs 3 \
     -o /tmp/<channel>.json https://get.halvo.dev/channels/<channel>.json
   task release:verify:published RELEASE_VERSION=V
   ```

10. On github.com: revoke the token of `halvo-sign` once the release is
    published:
    [Signing user (set up once)](../release.md#signing-user-set-up-once),
    step 8.

## Install the update

A panel installed from the packages (`install.sh`) updates from the UI.
As an admin, open **Updates** in the sidebar's **System** group. Details
are in [Updates and rollback](../operator/updates.md).

1. Select **Check for updates now** (**Jetzt nach Updates suchen**), or
   wait for the daily check:
   [Update information](../operator/updates.md#update-information).
2. Update the panel first: **Update the panel to {version}** (**Panel auf
   {version} aktualisieren**), then **Start the update** (**Update
   starten**). Wait for **Updated, stable**:
   [Panel update](../operator/updates.md#panel-update-package-install).
3. Then update the nodes under **Node updates** (**Knoten-Updates**): tick
   them, choose **Update the chosen nodes to {version}** and confirm:
   [Node updates](../operator/updates.md#node-updates).

A Docker Compose panel never updates itself; the Updates page shows the
command to run. Pin the new version with the image digest the Updates
page shows, as described in
[Docker Compose](../operator/updates.md#docker-compose). The signed manifest lists the SHA-256 of the image archive, and that
archive's `index.json` names the registry digest
([3. Publish](../release.md#3-publish-protected-environment)).

```sh
# .env: HALVO_IMAGE=<registry>/halvo-panel:<new version>@sha256:<digest>
docker compose pull && docker compose up -d
```

If an update fails, the run shows the failing step and its output. Most
failures roll back by themselves; a held run waits for your decision:
[Rollback](../operator/updates.md#rollback) and
[A failed stability watch](../operator/updates.md#a-failed-stability-watch).

## Recurring

A channel index is valid for at most 30 days. Clients refuse an expired
one and install nothing. Before then, re-issue it as the normal user, sign
the new `channels/<channel>.json` as `halvo-sign` and publish it with its
`.sigs`:
[Re-issuing the channel index](../release.md#re-issuing-the-channel-index).

```sh
cd tools/release
go run . index -dir ../../dist -version <latest> -previous <current channel index>
```
