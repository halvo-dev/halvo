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
