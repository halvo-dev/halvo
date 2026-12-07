# ADR-0014: The panel manages the restic keys per server, plus an admin recovery key

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (interview, item "Architecture 7b")

## Context

restic encrypts every repository. If the key is lost, all backups are unusable. According to the guardrail, a compromised node must not be able to delete backups. The guardrail in 04 also demands an answer to "key loss and recovery".

## Decision

- The **panel generates and stores** the restic key **per server**, encrypted in the panel database.
- In addition, during setup the admin saves an **admin recovery key** with which the backups can be restored even without the panel database.

## Rejected alternatives

- **Panel-managed only, without recovery key:** convenient, but losing the panel destroys all backups.
- **User sets the key per server themselves:** most private, but many lose it.

## Consequences

- restic supports multiple keys per repository (`restic key add`). Obvious approach: server key and recovery key are two keys on the same repository; when the key is replaced, the recovery key stays valid.
- This makes the panel database security-critical (the panel's encryption key must be stored separately from DB backups).
- The node needs the key during backup and restore. A compromised node can therefore read backups of this server; deletion protection must be solved via the storage access (see ADR-0013).
- Setting up the recovery key belongs in the installer and needs a clear warning about what happens without it.
- Open: one recovery key for the whole instance or per backup target; rotation of the recovery key.
