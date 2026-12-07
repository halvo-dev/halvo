# ADR-0004: v1 is pure parity; Pro module and own Free extras come in v2

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (interview, item 2; statement in chat: "For v1 I want Pelican / Pterodactyl parity first. On top of that I will then build my own features.")

## Context

Planned so far (01, 02): Paid v1 with Config Doctor, performance history and network check; in addition, in Free v1 as differentiation, self-update, Minecraft live values (TPS/MSPT, chunks, entities) and the two-stage reboot behavior.

## Decision

v1 is pure parity with the baseline from ADR-0005. Everything else comes in v2:

- **Halvo Pro** (closed): Config Doctor, performance history, network check
- **own Free extras:** Minecraft live values (TPS/MSPT, chunks, entities), two-stage reboot behavior and other differentiating features

Self-update is no longer a differentiator but part of parity (Pelican has it, see ADR-0005).

## Rejected alternatives

- **Parity plus Free extras** (self-update, MC live values as a reason to switch, Pro in v2).
- **Parity as milestone 1, release only with Pro** (had been recommended): same build order, but no release without a reason to switch.

## Consequences

- **Consciously accepted (Jonas was warned):** v1 brings no revenue and gives Pelican users hardly any reason to switch. Differentiation in v1 can only come from quality (security model, avoiding bugs of the reference projects, see parity list).
- Whether v1 is released publicly or is only an internal milestone is open.
- License keys, plans and payment are not needed for v1 (ADR-0017).
- Open v2 question from the chat: source for TPS/MSPT/chunks (own Paper/Velocity plugin, RCON or spark).
- Authoritative list for the v1 scope: `docs/parity/v1-parity-list.md`.
