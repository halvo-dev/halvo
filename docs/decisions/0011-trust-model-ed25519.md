# ADR-0011: Asymmetric trust model with Ed25519; node auth separate

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (interview, item "Architecture 3")

## Context

In Wings, a single node token is both the panel's login to the daemon and the HS256 key of all browser tokens (websocket, upload, download, backup download, transfer). Whoever knows it can forge any token; a rotation invalidates all active links. Both Wings analyses recommend separate and ideally asymmetric keys (`analyses/pelican-wings/w3-api.md` §6 no. 1, §7 "Redesign"; `analyses/pterodactyl/00-overview.md` §4).

## Decision

- The **panel signs** browser and daemon tokens with an **Ed25519 private key**. The **daemon only verifies** with the public key and cannot issue tokens itself.
- **Node authentication** (panel ↔ daemon for API calls in both directions) is separate from this and uses its own credentials.
- mTLS between panel and daemon may be added later.

## Rejected alternatives

- **mTLS plus Ed25519 already in v1:** most secure, but an own small CA and more effort.
- **Like Wings with two separate HMAC keys:** simple, but a compromised node can still forge tokens.

## Consequences

- A leaked node cannot forge tokens, not even for other nodes.
- Tokens additionally check `aud` (node ID), `iss`, `nbf`, `exp`, scope and are fail-closed (recommendation from `w3-api.md` §7).
- Key rotation in the panel must be planned (several valid public keys with key ID, so that rotation does not trigger mass invalidation).
- Open for the spec: format of the node credentials, enrollment of a new node (short-lived one-time token instead of a permanent auto-deploy key as in Pterodactyl), revocation lists for tokens (persistent or like Wings "everything before boot time invalid").
