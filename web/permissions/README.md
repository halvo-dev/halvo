# @halvo/permissions

The permission catalog and the operation → permission table, generated from `contracts/permissions.yaml` and `contracts/openapi/panel.yaml` by `go run ./tools/gen` (docs/architecture/05-frontend.md §2, §3). Do not edit `src/` by hand.

The UI only hides actions based on these permissions; the panel decides (AGENTS.md S-01).
