# ADR-0020: The panel's API contract is created as an OpenAPI file first

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (decision card E-02 on the architecture draft)

## Context

The panel needs an API for the SPA and for automation (Client and Application API with OpenAPI docs, P-API-01/02/05; ADR-0009). Halvo works "specs first" with parallel AI agents. Details: `docs/architecture/01-panel-backend.md` §3.

## Decision

The panel API contract lives as an OpenAPI file under `contracts/openapi/` and is the source. Go server interfaces and the TypeScript client are generated from it. Changes to the contract go through a separate PR that Jonas reviews; after that, implementation tasks work against the frozen contract.

## Rejected alternatives

- **Code first with Huma v2:** less duplicate work, but the contract only emerges with the code; frontend work waits for the backend.
- **TypeSpec → OpenAPI:** compact, but an additional toolchain and less agent experience.

## Consequences

- Breaking changes are detected in CI with `oasdiff`; generated code must be up to date.
- To be clarified before the first spec task: OpenAPI version and Go generator. oapi-codegen does not officially support OpenAPI 3.1 (as of 2025); the options are 3.0.3 with oapi-codegen or `ogen`.
- TS client per the draft: `openapi-typescript` + `openapi-fetch` with TanStack Query (recommendation, no ADR yet).
