# contracts/openapi/

See [../README.md](../README.md). `panel.yaml` is the panel HTTP API (OpenAPI 3.1, ADR-0020): `/api/client` for users, `/api/application` for admins and automation (SPEC-0001 D12).

Every operation must declare:

| Key | Rule |
|---|---|
| `security` | `[]` or `[{session: []}]` (the `__Host-halvo_session` cookie); no top-level default |
| `x-halvo-permission` | a key from `../permissions.yaml`, or `none`; `/api/application/` needs an `admin.*` key |
| `x-halvo-permission-by-field` | instead of `x-halvo-permission`: `{field, values}`; `field` is a required, top-level string enum of the only (JSON) request body, every enum value is mapped exactly once to a catalog key |
| `x-halvo-errors` | every code from `../errors.yaml` the operation can return, including `internal`, `rate_limited`, `unauthorized` (exactly when authenticated), `validation_failed` (parameters or body), `bad_request` (body) and `cross_origin_rejected` (non-safe methods). Never `maintenance`: `tools/gen` adds it implicitly to every operation outside the `public` access class, because the panel answers 503 `maintenance` (with `Retry-After`) to all of them while an update runs (SPEC-0012 D13); the generated tables list it. Bypass (SPEC-0012 D49(1)): the maintenance middleware lets through the `public` class, the session-establishing classes `primary_login`, `mfa_challenge`, `first_factor_setup`, `auth_state`, `logout` and `sudo`, and every request on a **session** whose user holds `admin.updates.manage` (root included); an API key is never exempt, whatever it holds. Everything else, including the first request after sign-in on a session without the grant, is 503 `maintenance` |

| `x-halvo-access` | the route class of `../access.yaml`, the SPEC-0009 § Access matrix (D38, D63, D85): which session states and API-key kinds reach the route; see below |

`tools/gen` generates the operation → permission table (`gen/permissions/operations.go`, `web/permissions`), the operation → error table (`gen/errors/operations.go`, `web/api-client/src/errors.ts`) and the access matrix with every operation's class (`gen/permissions/access.go`, `web/permissions`) from these keys.

### Access classes (SPEC-0009)

`../access.yaml` lists the credentials (`no_session`, `mfa_pending`, `mfa_setup_required`, `authenticated`, `account_key`, `application_key`) and one class per matrix row with a cell per credential: `allow`, `deny`, `sudo` (a sudo ticket of the last 15 min), `root_sudo` (sudo and a human root admin) or `none`. API keys authenticate with `Authorization: Bearer halvo_k_…` or `halvo_a_…` (SPEC-0009 D18); cookies are ignored on such requests and cookie plus bearer is refused with 400. `tools/gen` refuses an operation whose class

- is missing or unknown;
- allows `no_session` but whose `security` is not `[]`, or the reverse;
- is not `mfa_challenge` exactly under `/api/client/auth/mfa/`, not `first_factor_setup` exactly under `/api/client/auth/setup/`, not `setup_session` exactly under `/api/setup/` (SPEC-0012 D45(9): the setup wizard, authorized by its setup session cookie, never by an API key), not `client` under `/api/client/servers`, or not one of `application`, `account_read`, `account_mutation`, `auth_trust` under `/api/application/`;
- carries a grant permission outside `client`, `auth_trust` and `/api/application/`;
- lacks a code its class implies: `mfa_required` when a session state is refused, `api_key_not_allowed` when a key kind is refused, `api_key_ip_denied`, `token_invalid`, `account_suspended`, `mfa_required` and `bad_request` when a key kind is allowed, `sudo_required` for `sudo`, and `root_session_required` with `sudo_required` for `root_sudo`. The `public` class (outside the session model) implies nothing.

Field-level rules inside a route stay in its description: a username inside `updateAccount` needs sudo (D25), the trust fields of identity providers and the `root_only` settings need a human root session in sudo mode (D43, D49, D84).

## `daemon.yaml` (SPEC-0003 D22)

`daemon.yaml` is the daemon's File API on the data path, under `/api/servers/{server_id}/fs/` of a node's `public_url`; the browser calls it directly with a files token and the panel never proxies it. It uses the same YAML subset and `Problem` schema as `panel.yaml`, but its own keys (`tools/gen/datapath.go`):

| Key | Rule |
|---|---|
| `security` | `[{dataPathToken: []}]` (HTTP bearer), or `[]` together with `x-halvo-token-in-body` |
| `x-halvo-scope` | one data-path scope: `console`, `files.read`, `files.write`, `backup.download`, `transfer` (D2; the M1 scopes `file.upload` and `file.download` are unknown) |
| `x-halvo-data-perms` | the permissions the token must all carry (possibly `[]`); each must be allowed for the scope (D25: `files.read` → `files.read_content`; `files.write` → `files.create`, `files.update`, `files.delete`, `files.archive`, `files.read_content`; `console` → `console.command`; others none) |
| `x-halvo-data-perms-by-param` | instead of `x-halvo-data-perms`: `{param, values}`; `param` is a required string enum query parameter, every enum value is mapped exactly once to a non-empty permission list |
| `x-halvo-token-in-body` | only on `downloadFile` (`POST /api/servers/{server_id}/fs/download`, D8, D30) and `downloadBackup` (`POST /api/servers/{server_id}/backups/{backup_id}/download`, SPEC-0006 D57), which must use it, with `security: []`: `token`, a required string field of the only `application/x-www-form-urlencoded` body; every other operation uses bearer security |
| `x-halvo-route-class` | `transfer` exactly for operations with an `application/octet-stream` request/response body or an `application/gzip` response, `rest` otherwise (D40); a response may be one local `#/components/responses/` reference (resolved before the check), any other reference is rejected |
| `x-halvo-errors` | every code the operation can return, including `bad_request`, `internal`, `rate_limited`, `token_invalid`, `token_expired`, `session_revoked`, `authorization_unavailable`, `cross_origin_rejected`, `not_found`, `server_not_ready`, `forbidden` (when permissions are required) and `validation_failed` (parameters or body); never `unauthorized` |

`tools/gen` generates `gen/daemonapi` (oapi-codegen models and strict server; octet-stream bodies are `io.Reader`), `gen/datapath` (the endpoint → scope table with permissions, route class and errors, and the scope and permission enums with the D25 table) and `web/api-client/src/daemon-schema.ts` (`createDaemonClient` in `web/api-client/src/index.ts`).

## `compat/` (SPEC-0016)

The API for clients of Pterodactyl 1.15.3 and Pelican 1.0.0. The shapes are those of the recordings in `test/compat/testdata`; `tools/gen` compares every recording with them. Nothing here changes `panel.yaml`: a compat route calls the native service, which checks every permission again (S-01).

| File | Content |
|---|---|
| `routes.yaml` | every upstream route with its dialects, mapping, native operations and permissions; a route that is not applicable names the native code of its refusal |
| `compat.yaml` | OpenAPI document with one operation for each mapped route (`x-halvo-route`); the `x-halvo-…` keys at its head say where the two dialects differ |
| `errors.yaml` | native code → status, code and text for each dialect. A new code in `../errors.yaml` needs a row here, or `task gen` fails |
| `permissions.yaml` | upstream names of subuser permissions, the resource matrix of application keys, the names in Pelican roles |
| `activity.yaml` | events with another name upstream |

`tools/gen` (`compat*.go`) writes `gen/compat`: the inventory (`Routes`, `Includes`, `MaskedFields`), the request and answer types, `Encode` for one dialect, `AnswerTo` for errors, and the name tables.

The generator refuses a route whose native operation is closed to the kind of key it takes, and one that does not name a permission of its native or daemon operation. Every permission, relationship, masked value and secret field is also in `tools/gen/testdata/compat-permissions.txt`; change that file by hand together with the contract, nothing writes it. A request field that no recording has names its source in its description. `test/compat/vectors` has the cases for values that an answer masks.
