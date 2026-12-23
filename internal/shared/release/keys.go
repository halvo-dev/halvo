package release

// BuiltinKeys are the two production release key slots (SPEC-0012 D4,
// ADR-0024), entered in a reviewed commit (release-keys.md §3). Slot 1 holds
// the minisign public key CDE318EA2269FB9C of 2026-12-23; its predecessor
// never signed a release. Slot 2 stays empty until the second key.
// deploy/install/install.sh and node.sh carry the identical list in
// HALVO_RELEASE_KEYS (`tools/release check` compares them).
//
// Rotation: a release signed by the old key carries the new key in the
// other slot. Never fill a slot from configuration, the environment or a
// linker flag; the slots are not strings, so -ldflags -X cannot set them.
// Test builds replace them through zz_testkeys.go (see the package doc).
var BuiltinKeys = [2]PublicKey{
	mustParsePublicKey("RWSc+2ki6hjjzXhiXUmAf6W/RVmIv8raYLcuok8Ntj66gHMIvLKe/giI"),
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
