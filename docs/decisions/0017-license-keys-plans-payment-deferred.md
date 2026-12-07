# ADR-0017: License keys, plans and payment processing deferred

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** consequence of ADR-0004 (Pro only in v2), recorded as such at the close of the interview

## Context

In 04, the open decisions "before Paid v1" were: license keys (signed online or offline, behavior on an expired subscription, or via Halvo account), plans (names, limits, support) and payment processing (merchant of record like Paddle/Lemon Squeezy or Stripe directly). With ADR-0004 there is no longer a paid offering in v1.

## Decision

These three topics are not decided before v1. They are only taken up again with the planning of v2 (Pro module).

## Rejected alternatives

- Make the decision now, even though there is nothing to sell in v1.

## Consequences

- v1 contains no code for license checks, plans or payment.
- To be decided before v2 at the latest; the question "license key or Halvo account" is tied to the cloud account (ADR-0002).
