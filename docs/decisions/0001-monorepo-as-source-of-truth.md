# ADR-0001: Private GitHub monorepo is the source of truth

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (interview, item "Way of working 1")

## Context

On 2026-11-22, more than 15 decisions were made that partly contradict the existing documents 01–04. At first they existed only in the chat and in the project memory. Coding agents outside the chat project see neither. For agents and against hallucinations, there needs to be a single place that everyone reads.

## Decision

The private GitHub monorepo `keel-projects` is the single source of truth for product documents, decisions (ADRs), specs and, later, the code. Changes go through pull requests.

## Rejected alternatives

- **Project files in the chat project:** no setup, but invisible to coding agents outside the project.
- **Notion:** convenient for reading, cumbersome for coding agents, weak versioning.

## Consequences

- Decisions are stored as ADRs under `docs/decisions/` (one file per decision). New decisions supersede old ones via a new ADR with status "superseded by ADR-XXXX", never by silent overwriting.
- In case of conflicts: ADR before product document (`docs/01`–`04`) before analysis (the code analyses of the reference projects).
- Fits the planned setup from 01: pnpm + Taskfile, `AGENTS.md` (with an agent-specific file pointing to it) and task files for agents.
- Open: the agent-specific file, task file format and repo layout for code (`apps/`, `packages/` …) are not yet defined. *(Resolved on 2026-11-22: `AGENTS.md`, the agent file, the task file format and the repository layout; the last three are maintainer notes since the public/internal split, TASK-0324.)*
