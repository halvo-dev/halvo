package release

// BuiltinKeys are the two production release key slots (SPEC-0012 D4,
// ADR-0024), entered by Jonas in a reviewed commit (TASK-0334, release-keys.md
// §3). Slot 1 holds the minisign public key with key ID FA2FB7405E648E08,
// generated offline on 2026-12-02; slot 2 stays empty until the second key.
// deploy/install/install.sh and node.sh carry the identical list in
// HALVO_RELEASE_KEYS (`tools/release check` compares them).
//
// Rotation: a release signed by the old key carries the new key in the
// other slot. Never fill a slot from configuration, the environment or a
// linker flag; the slots are not strings, so -ldflags -X cannot set them.
// Test builds replace them through zz_testkeys.go (see the package doc).
var BuiltinKeys = [2]PublicKey{
	mustParsePublicKey("RWQIjmReQLcv+gPVH4b95fePHaZfUPZPcgv7u5q04vXu7uTVfC/cOE39"),
	{},
}

// BuiltinKeyIDs returns the key IDs of both slots as minisign prints them,
// "" for an empty slot. `halvo version --json` and `halvod version --json`
// report them so release:sign and release:verify can compare them with the
// production key IDs (SPEC-0012 D32).
func BuiltinKeyIDs() [2]string {
	var ids [2]string
	for i, k := range BuiltinKeys {
		if !k.IsZero() {
			ids[i] = k.KeyID().String()
		}
	}
	return ids
}

// TestKeyBuild reports whether the binary was built with the
// halvo_testkeys tag, whose key slots hold throwaway test keys.
func TestKeyBuild() bool { return testKeyBuild }
