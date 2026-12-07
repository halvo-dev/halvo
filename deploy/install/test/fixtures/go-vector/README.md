# Go-generated minisign vector

Generated once with `internal/shared/release/releasetest` (the Go
verifier's own test helper, SPEC-0012 D3) from a fixed seed: a throwaway key
(`key.pub`, key ID `1F2E3D4C5B6A7988`), a channel index and a manifest
written with `json.MarshalIndent` like `tools/release`, each with its
`.sigs` document (compact JSON). The trusted comment of the index carries
`\t` and `\u003c\u0026\u003e` escapes. `verify.bats` checks that the shell
verifier accepts exactly these bytes and refuses any change, so the shell
and the Go verifier agree on the format. Only the public key is kept.
