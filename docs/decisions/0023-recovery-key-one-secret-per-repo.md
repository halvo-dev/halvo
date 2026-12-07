# ADR-0023: One admin recovery secret per instance, from it an own recovery key per repository

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (decision card E-04)
- **Resolves:** open item from ADR-0014 ("one recovery key for the whole instance or per backup target; rotation")

## Context

ADR-0014 requires an admin recovery key with which backups can be restored even without the panel database. restic allows multiple keys per repository. Details: `docs/architecture/04-backups-restic.md` §4.

## Decision

- During installation, Halvo generates **one** recovery secret (256 bits) and shows it **once** as a word list (24 words). The panel does **not** store the secret.
- Each repository gets its **own** recovery key as a second restic key.

**Technical clarification (compared to the card text "derived per repo"):** a purely symmetric derivation (HKDF from the secret) would only work if the panel knew the secret; it is not supposed to. Hence asymmetric:

1. An X25519 key pair is derived deterministically from the secret. The panel stores only the **public** key.
2. For each new repository, the panel generates a random recovery password, adds it via `restic key add` and **encrypts it to the public recovery key** (HPKE per RFC 9180, in Go from 1.26 on as `crypto/hpke`).
3. The encrypted password is stored in the panel DB **and** as a small file next to the repository in the backup target, so that recovery also works without the panel DB.
4. Offline recovery: `halvo recover --words … --repo …` derives the private key, decrypts the password and opens the repository.

## Rejected alternatives

- **One recovery key per backup target:** less damage on a leak, but several word lists.
- **Fixed recovery key stored in the panel:** does not protect against loss or leak of the panel DB.

## Consequences

- Only one word list to keep safe. Whoever has it can read all backups of the instance; therefore keep it offline only. The installer enforces a confirmation (e.g. asking for three words) and warns clearly.
- **Rotation:** new secret → new public key → a job generates a new recovery password per repository, adds it, removes the old one and stores the new encrypted file. The panel can do this because it has the server key of every repository.
- The check value in the panel makes it possible to confirm entered words without storing the secret.
- The file format of the encrypted recovery file is part of `contracts/` and versioned.
