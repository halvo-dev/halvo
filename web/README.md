# web/

The Halvo Panel frontend: React + TypeScript SPA, built with Vite, managed as a pnpm workspace (ADR-0009, docs/architecture/05-frontend.md).

| Package | Content |
|---|---|
| `app/` | The SPA (see [app/README.md](app/README.md)) |
| `api-client/` | Generated from `contracts/openapi/` (placeholder) |
| `ws-types/` | Generated from `contracts/ws/` (placeholder) |
| `permissions/` | Generated from `contracts/permissions.yaml` (placeholder) |

The workspace root is the repository root (`pnpm-workspace.yaml`). Run `pnpm install` there.
