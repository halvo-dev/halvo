# ADR-0044: Cloud backup key is random, unlocked by passkey, with an emergency kit

- **Status:** accepted
- **Date:** 2026-12-02
- **Decided by:** Claude, delegated by Jonas ("simple for the user, but secure", 2026-12-02)

## Context

Cloud backups contain player data and must be encrypted on the client (idea note, threat model). After months of inactivity, users rarely still have their recovery words at hand. Home Assistant creates the backup key automatically and offers an "emergency kit" download; without it there is no restore, and users lose it. Bitwarden unlocks an end-to-end encrypted vault with a master password or with a passkey through the WebAuthn PRF extension.

## Decision

1. On first connect, the panel generates a **random account backup key**. It is not derived from the account password, so a password reset does not destroy data and a weak password does not weaken the encryption.
2. The running panel keeps the key locally, encrypted with the panel master key. Ongoing backups need no user input.
3. The account stores the key **only wrapped**: once with the user's passkey (WebAuthn PRF), once with the emergency kit. Halvo never sees the plain key.
4. **New installation after a break:** sign in with the passkey, which unwraps the key. Synced passkeys survive a new computer.
5. **Fallback:** the emergency kit (file plus printable QR code with a word list). Setup actively asks whether the kit was saved.
6. Without passkey and kit, the data is lost. Setup says this plainly.
7. The local recovery secret of ADR-0023 stays for local and own-S3 backups. When an instance connects to the account, that secret is additionally stored wrapped with the account key, so old own-S3 backups become restorable by login too.

## Rejected alternatives

- **Key derived from the account password:** password reset means data loss; weak passwords weaken the key.
- **Word list only:** most secure, but fails the main use case of coming back after months.
- **Key escrow at Halvo:** most convenient, but Halvo could read the data, becomes a valuable target and carries full GDPR duties for the content.

## Consequences

- A later spec covers PRF browser support, the fallback for browsers without PRF, and the handover of the unwrapped key from the account sign-in to the local panel without Halvo seeing it.
- Deleting cloud data requires 2FA, independent of the key model.
