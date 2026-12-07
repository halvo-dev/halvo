# ADR-0039: Generate contracts with isolated Go tools and strict catalogs

- **Status:** proposed
- **Date:** 2026-11-23
- **Decided by:** pending (Jonas)

## Context

ADR-0020 requires contract-first panel APIs but leaves the OpenAPI version and
Go generator open. ADR-0019 fixes the outbound control connection; architecture
02 recommends ConnectRPC/Protobuf without selecting its toolchain. TASK-0003
establishes generation before feature contracts freeze these public names.

GitHub release metadata and tagged source were checked on 2026-11-23.
Context7 located the configuration and router documentation; release-tagged
files and successful generation are the version authority.

| Candidate | Versions checked | Findings | License |
|---|---|---|---|
| oapi-codegen | latest v2.9.0; selected v2.8.2 | Both support OpenAPI 3.1, typed strict interfaces and method/path registration on net/http ServeMux. | Apache-2.0 |
| ogen | v1.25.0 | OpenAPI 3.1, typed server interfaces, generated validation/codecs; implements http.Handler but routes internally with its generated radix router. | Apache-2.0 |
| Buf CLI | latest v1.75.0; selected v1.74.0 | Compiles without system protoc and runs local plugins; v1.75.0 requires an unreleased protobuf-go pseudo-version, while v1.74.0 accepts v1.36.12. | Apache-2.0 |
| protoc | v36.2 | Works with the Go/Connect plugins but needs native compiler provisioning for each platform. | BSD-3-Clause |
| protobuf-go / protoc-gen-go | v1.36.12 | Released Go message/descriptor generator and runtime. | BSD-3-Clause |
| Connect Go / protoc-gen-connect-go | v2.0.2 | Released unary and streaming bindings; module connectrpc.com/connect/v2. | Apache-2.0 |
| oapi-codegen runtime | latest v1.9.1; cooldown candidate v1.8.0 | v2.8.2's current seed output imports no runtime package, so neither version is a dependency; reassess when a contract first needs it. | Apache-2.0 |
| go-yaml | v4.0.0 | Stable strict decoder with node inspection and configurable parser limits. | Apache-2.0 AND MIT |

Both OpenAPI generators have current releases and maintained repositories;
neither is rejected for abandonment. OpenAPI 3.1 support does not promise that
every JSON Schema feature maps to Go; new constructs require targeted tests.

Versioned primary references:

- [oapi-codegen v2.8.2 README](https://github.com/oapi-codegen/oapi-codegen/blob/v2.8.2/README.md), [ServeMux adapter](https://github.com/oapi-codegen/oapi-codegen/blob/v2.8.2/docs/stdhttp-server.md), [configuration](https://github.com/oapi-codegen/oapi-codegen/blob/v2.8.2/docs/configuration.md), [v2.9.0 release](https://github.com/oapi-codegen/oapi-codegen/releases/tag/v2.9.0).
- [ogen v1.25.0 README](https://github.com/ogen-go/ogen/blob/v1.25.0/README.md), [version parser](https://github.com/ogen-go/ogen/blob/v1.25.0/openapi/parser/version.go).
- [Buf v1.75.0 module](https://github.com/bufbuild/buf/blob/v1.75.0/go.mod), [v1.74.0 module](https://github.com/bufbuild/buf/blob/v1.74.0/go.mod), [generation command](https://github.com/bufbuild/buf/blob/v1.74.0/cmd/buf/internal/command/generate/generate.go).
- [protoc v36.2](https://github.com/protocolbuffers/protobuf/releases/tag/v36.2), [protobuf-go v1.36.12](https://github.com/protocolbuffers/protobuf-go/releases/tag/v1.36.12), [Connect v2.0.2](https://github.com/connectrpc/connect-go/tree/v2.0.2), [go-yaml v4.0.0](https://github.com/yaml/go-yaml/tree/v4.0.0).

## Decision

Propose OpenAPI **3.1.0** with **oapi-codegen v2.8.2**, **Buf v1.74.0**,
**protoc-gen-go v1.36.12** and **protoc-gen-connect-go v2.0.2**.
The catalog parser uses **go-yaml v4.0.0**.

### Release cooldown

oapi-codegen **v2.9.0 was released on 2026-11-21**, two calendar days before
this decision. It changes defaults and is too recent for the chosen cooldown.
**v2.8.2 was released on 2026-10-31**, 23 calendar days before this decision;
it is the newest released version at least 14 days old and already supports
OpenAPI 3.1 (introduced in v2.8.0). Therefore no cooldown exception is needed.
Recheck release metadata, advisories, generated diffs and the complete test
suite before upgrades; use the newest release at least 14 days old unless a
documented security fix requires an earlier upgrade.
The latest runtime v1.9.1 is also only three days old (2026-11-20);
the present seed does not need that dependency.

### Isolated tool graph

The Go tool directives and their checksums live in
`tools/gen/toolchain.mod` / `tools/gen/toolchain.sum`.
Every tool invocation selects them explicitly:

```sh
go tool -modfile=tools/gen/toolchain.mod oapi-codegen ...
go tool -modfile=tools/gen/toolchain.mod buf ...
```

Buf invokes each plugin as `[go, tool, -modfile=tools/gen/toolchain.mod, <plugin>]`.
This uses a separate MVS graph and checksum file; Buf's minima for x/net, x/sys,
OpenTelemetry and protobuf do not raise requirements in the main go.mod.

The filename is deliberately an alternate modfile rather than `tools/go.mod`.
A real nested tools module would exclude both tools/gen and tools/repocheck from
the main module, breaking required commands such as `go run ./tools/repocheck`
and omitting their tests from `go test ./...`. The alternate filename achieves
dependency isolation without changing package boundaries or those quality gates.
It shares the module path and source tree; use `-modfile` only for generator tools.
The main module directly requires only Connect, Protobuf and the catalog parser;
the YAML parser is needed to compile and test the repository's own generator.

No global plugins, BSR service or system protoc are needed. An initial module
download requires network access; warm-cache generation is local.

### Contract names and metadata

Follow architecture 01 §3: the seed endpoint is `/api/client/health`; future
administrative resources use `/api/application/…`. No `/api/v1` prefix is
introduced. The seed health endpoint explicitly allows unauthenticated requests
and returns its version; degraded/ready health semantics remain feature work.

Follow architecture 02 §2 and ADR-0032:
`contracts/proto/halvo/daemon/v1/node_link.proto` defines
`halvo.daemon.v1.NodeLink`, unary Hello and a minimal bidirectional Connect.
Buf keeps STANDARD linting with the architecture's `Link` service suffix.

The permission catalog contains key, scope, group, action, English and German
descriptions, and grantable_to. Group/action must be identifier segments that
reconstruct the key with scope. Scope is server/admin; grant targets are subuser,
admin_role and api_key, without duplicates; admin permissions cannot be granted
to subusers. Generated `Describe(key)` exposes all metadata with a fresh grant
slice, and `All()` returns a fresh sorted list.

The error catalog defines RFC 9457 type URNs (`urn:halvo:problem:<code>`), English
title, HTTP status and stable code. The initial statuses are
400/401/403/404/409/422/429/500. Generated package `apierrors` supplies typed codes,
`Describe(code)` and HTTP-status lookup. Titles are literal text, not templates.
The panel Problem schema uses `application/problem+json`, standard type/title/
status/detail/instance members and extension member code. Its code/type/status
enums are checked against errors.yaml during every generation run, so future
non-Go clients retain the same catalog. Context-specific detail must be safe
public text; generated transport defaults are not an error policy.

### Strict parsing and publication

Catalogs have a 1 MiB byte limit, depth limit eight and a five-second parser
process deadline. Node inspection precedes strict typed decoding: strings must
have the YAML string tag, statuses must be canonical decimal integers, unknown
fields/duplicate keys/extra documents and all anchors, aliases and merge keys
are rejected. Strings reject Unicode control and formatting characters, including
bidi overrides. Negative unit tests and the fuzz corpus cover these cases.

Generation builds all four owned directories in `gen/.codegen-stage`. Failed
validation, writes or subprocesses leave published output unchanged. Successful
generation replaces the owned errors/permissions/openapi/proto directories,
removing obsolete files; publication errors roll back completed renames.
Unowned files such as gen/README.md remain intact. Per-file output is never
published partially; publication is recoverable rather than a cross-directory
filesystem transaction. An interruption during publication can leave recovery
directories; the next run refuses to discard a backup and requires inspection.

Subprocesses use bounded waits and Unix process groups so a deadline kills the
parser and tool/plugin descendants. Generated files contain standard headers,
sorted catalogs and no timestamps. CI runs `task gen:check` and `task attack`;
stale tracked files become deletions, and new untracked outputs are also rejected.

## Rejected alternatives

- **ogen:** maintained and capable, but its generated codecs/router add machinery
  beyond the existing net/http design; oapi-codegen directly fits ServeMux.
- **protoc plus plugins:** valid bindings, but adds a separately provisioned
  native compiler with platform-specific checksums.
- **Buf v1.75.0:** requires an unreleased protobuf-go minimum; retain v1.74.0
  until a released protobuf-go version satisfies the newer CLI.
- **Remote Buf plugins:** require BSR availability during generation.
- **OpenAPI 3.0.3:** no longer needed to accommodate the generator.
- **Tool directives in main go.mod:** allow development tooling to raise
  production dependency versions under MVS.
- **A nested tools/go.mod:** breaks existing main-module package paths and
  recursive checks; the alternate modfile isolates versions without that cost.

## Consequences

- Jonas's S-16 review and ADR approval remain mandatory; status stays proposed.
- No application handlers, authentication, authorization, reconciliation or
  operational stream protocol are implemented by these seed bindings.
- Both the strict adapter and ServeMux adapter default to text/plain errors
  exposing err.Error(); feature implementations must override both error hooks
  with catalog-backed RFC 9457 responses before exposing real failure paths.
- TypeScript generation and breaking-change baselines remain follow-up work;
  permission metadata and OpenAPI enums already support their future consumers.
- Tool upgrades require a generated diff, checksum/license inventory update,
  cooldown/advisory review and the full local validation suite.

### Dependency license inventory

Every requirement from main go.mod and the alternate tool modfile is listed
below with its exact version and module-wide licenses, including bundled code
identified in LICENSE/NOTICE files. All are AGPL-3.0 compatible; upstream notices
remain applicable. The task declaration contains the same union of requirements.

| Module | Version | License |
|---|---|---|
| `buf.build/gen/go/bufbuild/bufplugin/protocolbuffers/go` | v1.36.12-20261002170247-538130002972.2 | Apache-2.0 |
| `buf.build/gen/go/bufbuild/protodescriptor/protocolbuffers/go` | v1.36.12-20250109164928-1da0de137947.2 | Apache-2.0 |
| `buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go` | v1.36.12-20260825204119-511051f7f437.2 | Apache-2.0 |
| `buf.build/gen/go/bufbuild/registry/connectrpc/go/v2` | v2.0.0-20261009230124-4d217860dade.1 | Apache-2.0 |
| `buf.build/gen/go/bufbuild/registry/protocolbuffers/go` | v1.36.12-20261009230124-4d217860dade.2 | Apache-2.0 |
| `buf.build/gen/go/pluginrpc/pluginrpc/protocolbuffers/go` | v1.36.12-20241007202033-cf42259fcbfc.2 | Apache-2.0 |
| `buf.build/go/app` | v0.2.1-0.20260928213032-9a091f2dc726 | Apache-2.0 |
| `buf.build/go/bufplugin` | v0.11.1 | Apache-2.0 |
| `buf.build/go/bufprivateusage` | v0.1.0 | Apache-2.0 |
| `buf.build/go/interrupt` | v1.1.0 | Apache-2.0 |
| `buf.build/go/protovalidate` | v1.4.0 | Apache-2.0 |
| `buf.build/go/protoyaml` | v0.7.0 | Apache-2.0 |
| `buf.build/go/spdx` | v0.3.0 | Apache-2.0 |
| `buf.build/go/standard` | v0.1.1-0.20260325175353-2b287e071df5 | Apache-2.0 |
| `cel.dev/cel-go` | v0.32.0 | Apache-2.0 AND BSD-3-Clause |
| `cel.dev/expr` | v0.25.3 | Apache-2.0 |
| `connectrpc.com/connect/v2` | v2.0.2 | Apache-2.0 |
| `connectrpc.com/otelconnect` | v0.11.0 | Apache-2.0 |
| `github.com/Microsoft/go-winio` | v0.6.3 | MIT |
| `github.com/antlr4-go/antlr/v4` | v4.13.1 | BSD-2-Clause |
| `github.com/bufbuild/buf` | v1.74.0 | Apache-2.0 |
| `github.com/bufbuild/protocompile` | v0.14.2-0.20261013160345-b79bfe2f85df | Apache-2.0 |
| `github.com/bufbuild/protoplugin` | v0.0.0-20260414125817-25d1d281b46b | Apache-2.0 |
| `github.com/cespare/xxhash/v2` | v2.3.0 | MIT |
| `github.com/cli/browser` | v1.3.0 | BSD-2-Clause |
| `github.com/containerd/errdefs` | v1.0.0 | Apache-2.0 |
| `github.com/containerd/errdefs/pkg` | v0.3.0 | Apache-2.0 |
| `github.com/cpuguy83/go-md2man/v2` | v2.0.7 | MIT |
| `github.com/distribution/reference` | v0.6.0 | Apache-2.0 |
| `github.com/docker/cli` | v29.9.0+incompatible | Apache-2.0 |
| `github.com/docker/docker-credential-helpers` | v0.9.10 | MIT |
| `github.com/docker/go-connections` | v0.8.2 | Apache-2.0 |
| `github.com/docker/go-units` | v0.5.0 | Apache-2.0 |
| `github.com/dprotaso/go-yit` | v0.0.0-20220510233725-9ba8df137936 | MIT |
| `github.com/felixge/httpsnoop` | v1.1.0 | MIT |
| `github.com/getkin/kin-openapi` | v0.142.0 | MIT |
| `github.com/go-logr/logr` | v1.4.4 | Apache-2.0 |
| `github.com/go-logr/stdr` | v1.2.2 | Apache-2.0 |
| `github.com/go-openapi/jsonpointer` | v0.23.1 | Apache-2.0 |
| `github.com/go-openapi/swag/jsonname` | v0.26.0 | Apache-2.0 |
| `github.com/gofrs/flock` | v0.13.1 | BSD-3-Clause |
| `github.com/google/go-containerregistry` | v0.22.1 | Apache-2.0 |
| `github.com/google/uuid` | v1.6.0 | BSD-3-Clause |
| `github.com/inconshreveable/mousetrap` | v1.1.0 | Apache-2.0 |
| `github.com/jdx/go-netrc` | v1.0.0 | MIT |
| `github.com/klauspost/compress` | v1.20.3 | Apache-2.0 AND MIT AND BSD-3-Clause |
| `github.com/klauspost/pgzip` | v1.2.7 | MIT |
| `github.com/mattn/go-colorable` | v0.1.16 | MIT |
| `github.com/mattn/go-isatty` | v0.0.24 | MIT |
| `github.com/moby/docker-image-spec` | v1.3.1 | Apache-2.0 |
| `github.com/moby/moby/api` | v1.56.1 | Apache-2.0 |
| `github.com/moby/moby/client` | v0.6.2 | Apache-2.0 |
| `github.com/oapi-codegen/oapi-codegen/v2` | v2.8.2 | Apache-2.0 |
| `github.com/oasdiff/yaml` | v0.1.1 | MIT AND BSD-3-Clause |
| `github.com/oasdiff/yaml3` | v0.0.14 | Apache-2.0 AND MIT |
| `github.com/opencontainers/go-digest` | v1.0.0 | Apache-2.0 |
| `github.com/opencontainers/image-spec` | v1.1.1 | Apache-2.0 |
| `github.com/petermattis/goid` | v0.0.0-20260918085751-abfca077860b | Apache-2.0 |
| `github.com/quic-go/qpack` | v0.6.0 | MIT |
| `github.com/quic-go/quic-go` | v0.63.0 | MIT |
| `github.com/rivo/uniseg` | v0.4.7 | MIT |
| `github.com/rs/cors` | v1.11.1 | MIT |
| `github.com/russross/blackfriday/v2` | v2.1.0 | BSD-2-Clause |
| `github.com/santhosh-tekuri/jsonschema/v6` | v6.0.2 | Apache-2.0 |
| `github.com/segmentio/asm` | v1.2.1 | MIT |
| `github.com/segmentio/encoding` | v0.5.4 | MIT |
| `github.com/sirupsen/logrus` | v1.10.2 | MIT |
| `github.com/speakeasy-api/jsonpath` | v0.6.3 | Apache-2.0 |
| `github.com/speakeasy-api/openapi` | v1.24.0 | MIT |
| `github.com/spf13/cobra` | v1.10.2 | Apache-2.0 |
| `github.com/spf13/pflag` | v1.0.10 | BSD-3-Clause |
| `github.com/tetratelabs/wazero` | v1.12.0 | Apache-2.0 |
| `github.com/tidwall/btree` | v1.8.2 | MIT |
| `github.com/vmware-labs/yaml-jsonpath` | v0.3.2 | Apache-2.0 |
| `go.lsp.dev/jsonrpc2` | v0.10.0 | BSD-3-Clause |
| `go.lsp.dev/pkg` | v0.0.0-20210717090340-384b27a52fb2 | BSD-3-Clause |
| `go.lsp.dev/protocol` | v0.12.0 | BSD-3-Clause |
| `go.lsp.dev/uri` | v0.3.0 | BSD-3-Clause |
| `go.opentelemetry.io/auto/sdk` | v1.2.1 | Apache-2.0 |
| `go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp` | v0.72.0 | Apache-2.0 AND BSD-3-Clause |
| `go.opentelemetry.io/otel` | v1.47.0 | Apache-2.0 AND BSD-3-Clause |
| `go.opentelemetry.io/otel/log` | v1.47.0 | Apache-2.0 AND BSD-3-Clause |
| `go.opentelemetry.io/otel/metric` | v1.47.0 | Apache-2.0 AND BSD-3-Clause |
| `go.opentelemetry.io/otel/trace` | v1.47.0 | Apache-2.0 AND BSD-3-Clause |
| `go.uber.org/multierr` | v1.11.0 | MIT |
| `go.uber.org/zap` | v1.28.0 | MIT |
| `go.yaml.in/yaml/v3` | v3.0.5 | Apache-2.0 AND MIT |
| `go.yaml.in/yaml/v4` | v4.0.0 | Apache-2.0 AND MIT |
| `golang.org/x/crypto` | v0.58.0 | BSD-3-Clause |
| `golang.org/x/exp` | v0.0.0-20261011100332-faecfb24eb49 | BSD-3-Clause |
| `golang.org/x/mod` | v0.42.0 | BSD-3-Clause |
| `golang.org/x/net` | v0.61.0 | BSD-3-Clause |
| `golang.org/x/sync` | v0.24.0 | BSD-3-Clause |
| `golang.org/x/sys` | v0.49.0 | BSD-3-Clause |
| `golang.org/x/term` | v0.47.0 | BSD-3-Clause |
| `golang.org/x/text` | v0.43.0 | BSD-3-Clause |
| `golang.org/x/tools` | v0.52.0 | BSD-3-Clause |
| `google.golang.org/genproto/googleapis/api` | v0.0.0-20261005182115-fad411399dd8 | Apache-2.0 |
| `google.golang.org/genproto/googleapis/rpc` | v0.0.0-20261005182115-fad411399dd8 | Apache-2.0 |
| `google.golang.org/protobuf` | v1.36.12 | BSD-3-Clause |
| `gopkg.in/yaml.v3` | v3.0.1 | Apache-2.0 AND MIT |
| `mvdan.cc/xurls/v2` | v2.6.0 | BSD-3-Clause |
| `pluginrpc.com/pluginrpc` | v0.6.0 | Apache-2.0 |
