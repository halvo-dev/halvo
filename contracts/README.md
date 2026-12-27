# contracts/

The contracts between Halvo's components. Code is generated from these files; they are the source of truth (contract-first, AGENTS.md §4).

| Path | Contract | Used by |
|---|---|---|
| `openapi/` | Panel HTTP API (`panel.yaml`), OpenAPI first (ADR-0020); daemon File API on the data path (`daemon.yaml`, SPEC-0003 D22) | panel handlers, daemon File API, generated TS clients in `web/` |
| `openapi/compat/` | API that is compatible with Pterodactyl and Pelican (SPEC-0016): route inventory, requests and answers, closed tables of errors, permissions and activity names ([openapi/README.md](openapi/README.md)) | panel compat handlers and their permission matrix tests, through `gen/compat` |
| `proto/` | Panel ↔ daemon control channel (Protobuf, ConnectRPC) | panel, daemon |
| `ws/` | WebSocket messages on the data path (JSON Schema) | daemon, `web/` |
| `egg/` | Egg templating contract (`template.yaml`) and its conformance vectors (`template-vectors.yaml`); the egg schema `EggDefinition` lives in `openapi/panel.yaml`, its standalone copy in `gen/egg/egg.v1.schema.json` (ADR-0012, SPEC-0002 D1) | panel, daemon |
| `permissions.yaml` | Permission catalog | `authz.Check`, rights matrix tests |
| `errors.yaml` | Error codes visible to the outside | panel, daemon, `web/` |
| `access.yaml` | SPEC-0009 access matrix: route class × session state × API-key kind; every panel operation names its class in `x-halvo-access` | panel router and auth, `web/` |

Rules (AGENTS.md §4, §6):

- Contracts change only in a dedicated contract task, reviewed by Jonas. Implementation tasks list `contracts/**` under `forbidden_paths`.
- The whole folder is security-critical (S-16, `CODEOWNERS`).
- After a change, `task gen` must leave `gen/` and `web/` clean; CI checks this.

M1 (SPEC-0001, TASK-0007) fills `openapi/`, `proto/`, `ws/` and both catalogs; SPEC-0002 (TASK-0016) adds the egg contracts; SPEC-0003 (TASK-0021) adds the files and SFTP contracts, among them `openapi/daemon.yaml`. `go run ./tools/gen` validates every file before it generates anything:

- OpenAPI: every operation declares `security`, `x-halvo-permission` (a catalog key or `none`) or `x-halvo-permission-by-field`, and `x-halvo-errors` with every code it can return, including the shared ones (`tools/gen/openapi.go`).
- Daemon File API: every operation declares its token scope, its data-path permissions (allowed for the scope), its route class and its errors (`tools/gen/datapath.go`, [openapi/README.md](openapi/README.md)).
- Proto: `buf lint` and `buf breaking` against the M1 `node_link.proto` (`tools/gen/breaking/`) and against SPEC-0002's frozen one (`tools/gen/breaking-spec0002/`, SPEC-0003 D36).
- Additivity (SPEC-0002 D30, SPEC-0003 D36): no path, operation, parameter, component, property, `required` entry, enum value, error code or permission of the M1 contract (copied into `tools/gen/breaking/`) or of SPEC-0002's frozen contract (copied into `tools/gen/breaking-spec0002/`) is removed or renamed, no operation changes its permission, and no property becomes required (`tools/gen/additive.go`). Each later spec adds its frozen predecessor the same way; SPEC-0009 checks against SPEC-0008's tree (`tools/gen/breaking-spec0008/`, integration/m5, including its activity and settings catalogs, whose frozen events and keys `tools/gen/spec0009_test.go` keeps unchanged).
- Egg: `template.yaml` and `template-vectors.yaml` with the catalog bounds; every vector is re-rendered in a single pass and must match its expectation (`tools/gen/egg.go`).
- WS: only the JSON Schema subset in [ws/README.md](ws/README.md).
