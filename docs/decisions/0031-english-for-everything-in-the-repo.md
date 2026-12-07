# ADR-0031: Everything in the repository is written in English

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (decision card, then "translate everything now, including the commits")

## Context

Halvo is open source (AGPL-3.0, ADR-0015) and is meant to attract outside contributors. Until 2026-11-22, the documentation, ADR-0001 to ADR-0030 and the commit messages were in German. The README was already in English.

## Decision

- Everything checked into the repository is in **English**:
  - documentation, ADRs, specs and task files;
  - code, comments and identifiers;
  - file and folder names;
  - commit messages, branch names, and PR titles and descriptions.
- Existing documents, file names and the commit history were translated on 2026-11-22. The German state is kept on the local branch `backup/docs-entscheidungen-de`.
- The only exception is deliberately localized product content (UI translations via Lingui). German and English are both first-class UI languages.
- The language an agent or person uses in chat is not affected (AGENTS.md §10).

## Rejected alternatives

- **English code, German documentation:** outside contributors could not read specs and decisions.
- **German everywhere except identifiers:** too much of a barrier for an international project.

## Consequences

- No later translation step before the first public release.
- Field names in task and spec front matter are English (`allowed_paths`, `forbidden_paths`, `security_critical` …).
- References to old German paths (e.g. `docs/architektur/`) are invalid and must not be reintroduced.
