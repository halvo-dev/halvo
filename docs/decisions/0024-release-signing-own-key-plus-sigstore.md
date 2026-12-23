# ADR-0024: Releases are signed with an own Ed25519 key (minisign), additionally with Sigstore

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (decision card E-05)

## Context

Parity requires self-update for panel and daemon (P-BASE-07, D-SYS-10). Pelican and Wings only check a checksum from the same source, Pterodactyl checks nothing at all (parity list D1). Details: `docs/architecture/06-cross-cutting.md` §4.

## Decision

- Every release has a **manifest** (version, artifacts, SHA-256), signed with an **own Ed25519 release key in minisign format**.
- During self-update, panel and daemon check this signature against public keys **built into the binary** (two slots for rotation). The check works offline.
- **Additionally**, releases are signed keyless with Sigstore (cosign) and published with GitHub Artifact Attestations (SLSA provenance) and SBOM, so that anyone can verify the provenance publicly.
- The private release key is kept **offline by Jonas** (e.g. hardware token). Signing is a manual step; no agent and no CI workflow has access to it.
- The same signature secures the installation script and the APT repository (ADR-0021).

## Rejected alternatives

- **Sigstore only (keyless):** no key to manage, but more verification code (`sigstore-go`, TUF), network dependency, and a compromised release workflow can produce valid signatures.
- **Own key only:** no public provenance verification.

## Consequences

- A compromised CI workflow alone is not enough for a malicious update.
- Loss of the key: the second slot allows a switch via a regular update as long as one of the two keys is still available; an offline backup of the key is needed.
- The manifest format allows multiple signatures, so that a post-quantum signature (ML-DSA, Go 1.27) can be added later.
- Release flow: CI builds and signs via Sigstore → Jonas verifies and signs the manifest locally → publication.

## Amendment 2026-12-23: key and signing step of v1.0.0-beta.1

Decided by Jonas. This departs from "kept offline" above:

- The current key was made and is used on Jonas's Mac under his everyday macOS user, not on a separate machine, in a VM or under a separate signing user.
- minisign and `release:sign` run in a throwaway container. minisign, cosign, `gh` and Git come from the Debian archive, `release:sign` is built from the reviewed release commit. The container that made the key had no network access. The one that signs the release has it, because `release:sign` fetches and checks the draft before it signs, and uploads the signatures afterwards.
- That container gets Jonas's own GitHub login instead of the narrow token of a signing user.
- One password protects both the key and the disk image around it. The backup is tested, but it is not the separate offline backup that the key procedure asks for.
- Orca, Claude and Codex are stopped once, before the key is unlocked.
- Still in force: no agent and no CI workflow has access to the unlocked key or its password, and signing is a manual step.

Accepted risk: malware running as Jonas's user could capture the password and with it the key, and sign a malicious release. Where other pages call the key or the signing "offline", read it as "outside CI" for this release.
