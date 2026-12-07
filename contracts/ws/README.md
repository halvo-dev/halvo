# contracts/ws/

See [../README.md](../README.md). `console.schema.json` (JSON Schema 2020-12) defines the WebSocket console messages of the data path. `tools/gen` turns it into Go (`gen/ws`, strict decoders and encoders) and TS types (`web/ws-types`).

## Endpoint and authorization (SPEC-0001 § Console, § Data-path token)

| Item | Rule |
|---|---|
| Endpoint | `GET <node public_url>/api/servers/{server_id}/console` with a WebSocket upgrade (`ws`/`wss` from `http`/`https`); the panel returns this URL as `ConsoleToken.socket_url` |
| Origin | must equal the panel origin from enrollment, otherwise HTTP 403 and no WebSocket |
| First message | `auth` within 5 s (close 4408); `auth` again before expiry refreshes the token on the same connection |
| Token scope | the data-path token's `scope` must be exactly `console` (S-02); every other scope closes with 4401 |
| Server binding | the token's `srv` must equal the path's `server_id`, and `aud` the daemon's node ID; otherwise close 4401, with no output frame sent before |
| `command` | needs `console.command` in the token's `perms`; without it the daemon sends `error` with `forbidden` and keeps the connection open |

The panel issues the token from `POST /api/client/servers/{server_id}/console-token` after checking `server.console.read`; `perms` holds the console permissions the caller has (in M1 at most `console.command`, from `server.console.command`).

## Install output stream (SPEC-0014 D19, D60)

| Item | Rule |
|---|---|
| Endpoint | `GET <node public_url>/api/servers/{server_id}/install/stream` with a WebSocket upgrade; the panel returns this URL as `InstallLogToken.socket_url` |
| Origin, first message, server binding | as for the console |
| Token scope | exactly `install.read`, without perms (S-02); every other scope, `console` included, closes with 4401 |
| Messages | `auth`, `auth_ok` and `error` as for the console; the daemon sends only `install_state` (on connect and on every change) and `install_output` (the backlog of the running or last install, then live lines, hidden variable values redacted); the console never sends these two |

The panel issues the token from `POST /api/client/servers/{server_id}/install-log-token` after checking `admin.servers.install_log` on the server's node; the token never appears in a URL (SPEC-0009 D80). The same token reads the full log at `GET <node public_url>/api/servers/{server_id}/install/log` (`../openapi/daemon.yaml`).

SPEC-0014 also adds to the console: `stats` (D57, every 10 s while a client is attached), `console_state` (D2, `attached`/`detached`) and `pull_progress` (D13).

The generator supports exactly this subset and rejects every other keyword:

- Root: `$schema` (2020-12), `$id`, `title`, `description` and `oneOf` of message variants.
- Variant: `title` starting with `Client` (client → daemon) or `Server` (daemon → client), `type: object`, `additionalProperties: false`, `required` listing **every** property, and a `type` property that is a `const` discriminator.
- Property: a `string` with `maxLength`, optional `minLength` and an anchored, portable `pattern`; a `string` with an `enum`; an `integer` with `minimum` and `maximum` (within ±2^53−1); an `array` of such scalars with `maxItems` and optional `minItems`. `description` is allowed everywhere.

Halvo counts `minLength` and `maxLength` in UTF-8 bytes, which is stricter than JSON Schema's code points. The `error` variant's `code` enum may only list codes from `../errors.yaml`.
