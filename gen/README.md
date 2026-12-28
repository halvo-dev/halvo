# gen/

Go code generated from `contracts/` by `task gen`: `openapi/` and `daemonapi/` (oapi-codegen; the panel API and the daemon File API), `proto/` (buf), and from `tools/gen` itself `datapath/` (the File API endpoint → scope table and the data-path scope and permission enums, SPEC-0003 D22, D25), `errors/`, `permissions/` (catalogs and the operation tables) `ws/` (console messages) and `egg/` (the egg templating contract with its vectors, and `egg.v1.schema.json`, the standalone JSON Schema of `EggDefinition`), and `compat/` (the API that is compatible with Pterodactyl and Pelican: route inventory, types, error and permission tables, SPEC-0016). **Never edit by hand**; change the contract and regenerate. CI fails if `task gen` changes anything here.

`gen/` must not import anything under `internal/` (checked by `tools/repocheck imports`).
