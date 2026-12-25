# Release keys: Jonas's offline procedure

Only Jonas generates, stores and uses production private keys (ADR-0024,
SPEC-0012 D4). **Private keys never go into CI, the repository or a chat.**
No GitHub secret is required or consumed. `HALVO_RELEASE_KEYS` is the
**public-key trust-root list** in `deploy/install/install.sh` and `node.sh`,
not a private signing key or an environment override. The matching Go
trust roots live in the two `BuiltinKeys` slots of
`internal/shared/release/keys.go`. An empty list or slot fails closed.

## Provisioned public keys

Only public keys and their key IDs are recorded here; no private file,
password or backup location. Operators pass the public key to
`minisign -P` to verify a download (see
[Verify the script first](../operator/install.md#verify-the-script-first-recommended)).

| Slot | Public key ID | Public key (`minisign -P`) | Generated | Entered |
|---|---|---|---|---|
| 1 | `CDE318EA2269FB9C` | `RWSc+2ki6hjjzXhiXUmAf6W/RVmIv8raYLcuok8Ntj66gHMIvLKe/giI` | 2026-12-23, see [below](#how-the-current-key-was-made) | `BuiltinKeys[0]` and both installers' `HALVO_RELEASE_KEYS` |
| 2 | empty | | (second key follows) | |

The key is the same string as `BuiltinKeys[0]` in
`internal/shared/release/keys.go` and `HALVO_RELEASE_KEYS` in
`deploy/install/install.sh` and `deploy/install/node.sh`; compare it with
one of those files in the repository on GitHub, which is served
independently of the download host, before you trust it.

### How the current key was made

The first key in slot 1, `FA2FB7405E648E08` of 2026-12-02, was replaced on
2026-12-23 because its passwords were lost. It never signed a release, no
published version trusts it, and none ever will.

Jonas created the current key on his Mac, not on a separate offline
machine: minisign ran in a throwaway container without network access, with
Orca, Claude and Codex stopped. The private key exists only encrypted with its
password, inside an encrypted disk image with a tested backup: a test
message signed with the backup copy was verified before the public key was
entered here. `v1.0.0-beta.1` uses the same kind of container instead of the
signing user of §4, and the backup is not yet the separate offline one of
§2. The amendment of
[ADR-0024](../decisions/0024-release-signing-own-key-plus-sigstore.md#amendment-2026-12-23-key-and-signing-step-of-v100-beta1)
states what differs and the accepted risk.

`tools/release check` (part of `task lint`) refuses when either installer's
`HALVO_RELEASE_KEYS` differs from the filled slots of `keys.go`;
`deploy/install/test/common.bats` and
`internal/shared/release/keys_test.go` `TestProductionKeySlots` pin the
values. A reviewed commit that fills slot 2 or rotates a key updates the
table, both lists and those tests together.

## Catalog key

The signed egg catalog at `eggs.halvo.dev` has its own key, separate from
the release keys (decided on 2026-12-16; SPEC-0012 D24). Its trust root is
`CatalogKeys` in `internal/shared/release/catalogkeys.go`: the panel
verifies egg indexes only with these slots and never with a release key,
and `eggcatalog sign` refuses a release key. Generation, signing and
re-signing are in [Egg catalog](egg-catalog.md); storage and backups
follow §1 and §2 below.

| Slot | Public key ID | Public key (`minisign -P`) | Generated | Entered |
|---|---|---|---|---|
| 1 | empty (placeholder) | | not yet ([Generate the catalog key](egg-catalog.md#generate-the-catalog-key-once-offline)) | |
| 2 | empty | | (rotation) | |

While both slots are empty, panels refuse the default egg catalog. The
reviewed commit that fills slot 1 updates this table and
`TestCatalogKeySlots` together.

## 1. Generate offline

On Jonas's trusted offline machine, with minisign installed and trusted,
choose an encrypted removable volume or another private directory outside
every source checkout. Disable terminal recording and remote sharing.
Jonas's storage is the encrypted image `~/HALVO-RELEASE-KEY.dmg`
(`hdiutil create -size 50m -fs APFS -encryption AES-256 -volname
HALVO-RELEASE-KEY ~/HALVO-RELEASE-KEY.dmg`), attached at `/Volumes/HALVO-RELEASE-KEY`.
The commands below do it by hand; no agent runs them or reads the
resulting key:

```sh
umask 077
mkdir -p /Volumes/HALVO-RELEASE-KEY/release-keys
minisign -G \
  -p /Volumes/HALVO-RELEASE-KEY/release-keys/halvo-1.pub \
  -s /Volumes/HALVO-RELEASE-KEY/release-keys/halvo-1.key
```

Enter a strong unique password at minisign's prompt. Never use `-W`
(unencrypted secret key), put the password in an argument, or paste key
material into a chat. Generate the second pair independently with names
`halvo-2.pub` / `halvo-2.key` when preparing the second slot.

## 2. Store and verify recovery

Keep the password-protected private files on offline encrypted storage and
a second offline backup in a separate physical location. Store the password
separately. Jonas alone tests restoring the backup and signing/verifying a
disposable message locally before relying on it. Record only public key IDs
and the backup verification date in the release checklist; never record a
private file, password, screenshot or seed there. Keep the signing account
or VM free of unrelated credentials and untrusted software.

## 3. Establish public trust roots

Transfer **only `.pub` files** to the reviewed release checkout. Jonas
checks their full public values and key IDs over an independent trusted
channel. In an S-16 reviewed key-provisioning task, he enters the public
key(s) in `BuiltinKeys` and the identical public list in both installers'
`HALVO_RELEASE_KEYS` arrays. The slots are Go `PublicKey` values; they are
never set via ldflags, environment or downloaded configuration. Adapt the
test that pins the production slots (`TestProductionKeySlots`) in that
same reviewed task and run its security/attack checks. TASK-0160 changes
none of those security-critical files.

Build production binaries and inspect `halvo version --json` and
`halvod version --json`: both must report exactly the intended public key
IDs, without test keys. Check the installer lists match them. Public keys
are distributable; private keys stay offline. Do not create a GitHub secret:
the release workflow intentionally consumes no signing secret, and a secret
named `HALVO_RELEASE_KEYS` would not configure either verifier.

## 4. Sign a release

(Except for `v1.0.0-beta.1`, see
[above](#how-the-current-key-was-made).)

Follow [the complete release procedure](../release.md#2-rebuild-and-sign-jonas-locally-two-contexts).
Jonas checks the candidate, CI provenance, local reproducible rebuild,
artifact comparison and production key IDs before the offline signing step.
The rebuild (`release:rebuild`) runs the tag's build code and never runs as
the signing user. Signing (`release:sign`) runs only in the dedicated
signing macOS user (or VM), with root-owned `minisign` (and a root-owned or
static `libsodium`), `cosign`, `gh` and `git` and a `tools/release` binary
built from the reviewed `main` checkout before the key's encrypted disk
image is mounted. The signing user gets its own copy of `HALVO-RELEASE-KEY.dmg`
and attaches it at `~/halvo-key`, so the key is
`~/halvo-key/release-keys/halvo-1.key` there; the one-time hand-over
(copy, `-owners on`, `chown`) and whether the copy in the admin user's home
stays are in [the release procedure](../release.md#signing-user-set-up-once).
Log into the signing user only through fast user switching or the login
window, never `su`, `sudo -u` or `ssh` from another user's terminal. Unlock
the key only at minisign's prompt after reviewing the summary, and detach
the image afterwards.
Only signatures and public information leave the signing environment.
Jonas alone uploads signatures and approves publishing. Installer script
sidecars follow [install signatures](install-script-signatures.md).

## 5. Second slot and rotation

1. While the old key is trusted, generate the replacement offline and back
   it up as above. Keep the old private key available through the overlap.
2. Ship a reviewed release **signed by the old key** that puts the new
   public key into the other slot (and both installer lists). Clients that
   know only the old key can verify this bridge release.
3. During overlap, Jonas signs with both keys using the same work directory
   as described in the release procedure; `.sigs` accumulates both
   signatures. A standard script `.minisig` contains the latest signing
   key only, so publish which accepted public key operators should use.
4. Verify upgrades from old-only and dual-key installations and allow
   operators to reach the bridge release. Then ship a reviewed release
   removing the retired key and, if needed, filling that slot with the next
   standby key. Record public IDs, bridge version and retirement date.

One compromised accepted key can authorize replacement of both slots
(SPEC-0012 D38(9)); two slots enable rotation, not threshold signing.

## 6. Loss or suspected compromise

If a private key is lost, recover from the tested offline backup. If it
cannot be recovered but another already trusted slot's private key remains,
use that key for a reviewed bridge release and retire the lost key. A new
key unknown to installed clients cannot authenticate its own replacement.

On suspected compromise, stop signing/publishing, keep incident evidence
private, identify affected releases, and have Jonas coordinate revocation,
public notice and replacement through an independent authenticated channel.
Use a remaining uncompromised trusted key only after assessing whether
clients could already trust an attacker-controlled bridge release. Offline
or frozen clients may require manual verification and trust-root replacement;
do not claim rotation repairs them automatically. If all trusted private
keys are lost or compromised, there is no secure automatic in-band recovery:
Jonas must distribute independently authenticated public keys and a manual
upgrade/reinstall procedure. Never temporarily disable signature checks or
introduce a test key into a production artifact.
