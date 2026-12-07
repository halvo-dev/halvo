# ADR-0016: Trademark search for "Keel" deliberately later

- **Status:** superseded by ADR-0032
- **Date:** 2026-11-22
- **Decided by:** Jonas (interview, item "Legal 2")

## Context

In 04, the trademark search (DPMA/EUIPO, domain for the umbrella brand) was listed as "now, before a community forms". There is keel.sh, a Kubernetes tool, i.e. in the same technical field. The proposal was a search in DPMA, EUIPO and WIPO for classes 9 and 42 plus available domains, optionally with fallback names.

## Decision

The trademark search is deliberately done later. The working name remains "Keel".

## Rejected alternatives

- **Start now.**
- **Start now, with three to five vetted fallback names** (had been recommended).

## Consequences

- The risk grows with everything that is created publicly under the name (repo, domain, community, package names). As long as the repo is private and nothing is published, it is low.
- Latest sensible point in time: before the first public release, or before a public repo, domain purchase and community building.
- Bundle names in the code (Go modules, binary names, config paths) in one place where possible, so that a rename stays cheap.
