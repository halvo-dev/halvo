# contracts/proto/

See [../README.md](../README.md). `halvo/daemon/v1/node_link.proto` is the panel ↔ daemon control channel (ConnectRPC, ADR-0019): `NodeLink` (`Hello`, `Connect`, `GetServer`, and from SPEC-0003 `AuthenticateSftp`, `RenewSftpSessions`, `GetRevocationSnapshot`) and `EnrollLink` (`Enroll`).

Changes are additive: `buf breaking` (FILE) runs in every `go run ./tools/gen` against the M1 version (TASK-0007's final file) in `tools/gen/breaking/` and against SPEC-0002's frozen version (TASK-0016's final file, SPEC-0003 D36) in `tools/gen/breaking-spec0002/`, and `buf lint` (STANDARD, `service_suffix: Link`). Never rename the file, a service, an RPC or a message, and never renumber a field.

## Authentication

| RPC | Credential |
|---|---|
| `NodeLink.Hello`, `NodeLink.GetServer`, `NodeLink.AuthenticateSftp`, `NodeLink.RenewSftpSessions`, `NodeLink.GetRevocationSnapshot` | node assertion (SPEC-0001 § Node assertion) in the HTTP header `Authorization: Bearer <JWS>` of each request, with a fresh `jti` per request |
| `NodeLink.Connect` | the same header on the stream setup request, with a fresh `jti` per stream; the assertion is checked once at setup |
| `EnrollLink.Enroll` | the one-time enrollment token in `EnrollRequest.enrollment_token`; no node assertion |

The panel verifies the assertion before it reads the request body, and rejects a missing, invalid, expired or replayed assertion with `unauthenticated` and `node_auth_failed`. This is a transport rule: it is not part of the protobuf messages and changes no wire format of them.
