// Package release verifies signed Halvo releases offline (SPEC-0012 D1–D4,
// ADR-0024).
//
// A release is described by manifest.json and listed in a channel index
// (channels/<channel>.json). Both files carry detached minisign signatures in
// a "<file>.sigs" JSON document. The verifier accepts only prehashed minisign
// signatures (algorithm "ED": Ed25519 over BLAKE2b-512 of the file) whose
// global signature over signature and trusted comment also verifies, from a
// key in one of the two built-in key slots (keys.go). Legacy "Ed" signatures,
// unknown key IDs, an expired index (also when a verified index is reused
// past its deadline), an index issued more than 24 h in the future, an index
// older than the last accepted one, a manifest that is not listed in the
// accepted index and a downgrade are refused.
//
// Signatures are checked over the exact file bytes before the JSON is parsed;
// every input is bounded in size, nesting depth and entry count (S-07). The
// package has no network code: callers fetch through internal/shared/safehttp
// and map the returned errors to codes from contracts/errors.yaml (for
// example ErrKeysMissing to release_keys_missing).
//
// # Keys
//
// BuiltinKeys holds the production public keys, entered by Jonas in a
// reviewed commit (ADR-0024); with both slots empty NewBuiltinVerifier
// returns ErrKeysMissing. The slots are Go values, not
// strings, so no linker flag (-ldflags -X) can change them.
//
// Test builds (build tag halvo_testkeys) replace the slots with throwaway
// keys from a generated, git-ignored file zz_testkeys.go in this directory
// (SPEC-0012 D32). The test job that generates the key pair writes it as:
//
//	//go:build halvo_testkeys
//
//	package release
//
//	func init() { useTestBuildKeys("RWQ…") } // minisign public key line(s), at most two
//
// The private key never leaves that job and the file is never committed. A
// tagged build never trusts the production keys: it starts with empty slots
// (testkeys_on.go) and holds only the keys of zz_testkeys.go.
package release
