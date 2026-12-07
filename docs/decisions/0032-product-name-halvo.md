# ADR-0032: The platform is named "Halvo"

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (decision card, after two rounds of name screening)

## Context

"Keel" was a working name (ADR-0016 deferred the trademark search). A screening on 2026-11-22 found:

- a registered EU trademark "Keel" (EUIPO 019103728, Keel Solution ApS, classes 9, 35, 42, registered 2025-03-01), plus a registered US mark and a pending US application in class 42;
- keel.sh, a Kubernetes deployment tool in the same technical field;
- keel.dev, keel.io, keel.gg, keel.com and the GitHub names `keel` and `keelhq` already taken.

Criteria for a new name: short, easy to pronounce in German and English, works as an umbrella brand with suffixes ("X Panel", "X Pro", "X Daemon"), not game-specific, no "Minecraft" in the name (Mojang usage guidelines), no collision with known DevOps, container or game server projects, and suitable for a standalone logo (no ship's wheel, which Kubernetes and Helm use).

About 50 candidates were screened in two rounds (dictionary words, then coined words). Details and sources: research report "Namensfindung für die Plattform (bisher Keel)" in the project workspace.

## Decision

- The product name is **Halvo** (pronounced "HAL-vo"). It is a coined word without a fixed meaning.
- The naming scheme stays: **Halvo Panel**, **Halvo Daemon**, **Halvo Pro**. Features get no names of their own.
- Technical names: CLI and binaries `halvo` and `halvod`, Go module path and container image names under `halvo`.
- Logo direction: a half-filled circle, or two half circles forming a whole (panel and daemon).

## Screening result for Halvo (not a legal clearance)

- Trademarks (WIPO Global Brand Database: EUIPO, DPMA, WIPO/Madrid, USPTO, UKIPO): only one figurative mark "Halvo" by a Latvian company in class 36 (financial services), designated for Poland. Nothing in classes 9 or 42.
- Domains on 2026-11-22: halvo.dev and halvo.gg available; halvo.com listed for sale (about 8,800 USD).
- GitHub: the login `halvo` was not taken.
- Same-named products: a Bitcoin halving app and a habit-tracking app, both unrelated.

## Rejected alternatives

- **Keep "Keel":** registered EU trademark in our classes plus keel.sh.
- **Skerry, Tarn, Kelvik:** viable or partly viable, but each needed a suffix for the domain or the GitHub organization (Tarn also has fresh trademark applications in classes 9/42).
- **Holm, Nodus, Atoll, Cairn, Corbel, Morvo:** existing trademarks in classes 9 or 42.
- **Orvo, Solvik, Kavel, Nauvo, Talus, Gimbal, Plinth, Lotse:** confusingly close to existing companies or products in software, hosting or gaming.

## Consequences

- Supersedes ADR-0016 (trademark search later): the search has been done, as a screening only.
- Before anything public (repo, domain, community): a short check by a trademark attorney (EUIPO and DPMA, classes 9, 42 and possibly 41). Jonas registers the domain and the GitHub organization himself.
- All documents, file names and identifiers move from "Keel" to "Halvo" in one rename change. The local folder name `keel-projects` can stay until the repository is published.
- Decisions that only mention "Keel" as the product name stay valid unchanged; the name in them is read as "Halvo".
