package release

// CatalogKeys are the two key slots of the signed egg catalog at
// eggs.halvo.dev (SPEC-0012 D24 as amended on 2026-12-16, TASK-0619). They
// are a trust root of their own, separate from BuiltinKeys: the release keys
// never verify an egg index and the catalog keys never verify a release.
//
// PLACEHOLDER: both slots are empty. Jonas generates the catalog key
// offline (docs/release/egg-catalog.md, "Generate the catalog key") and
// enters its public key in slot 1 in a reviewed S-16 commit, together with
// the row in docs/release/release-keys.md and the test that pins the slots
// (TestCatalogKeySlots). No agent generates or enters a catalog key. While
// both slots are empty, NewCatalogVerifier returns ErrKeysMissing and the
// panel refuses the default egg source (fail closed).
//
// Like BuiltinKeys, the slots are Go values, not strings: no configuration,
// environment variable or linker flag (-ldflags -X) can fill them.
var CatalogKeys = [2]PublicKey{
	{}, // slot 1: PLACEHOLDER for Jonas's offline catalog key (halvo-catalog-1.pub)
	{}, // slot 2: empty until a rotation
}

// catalogSlots returns the slots the catalog verifier trusts. A test build
// (halvo_testkeys) trusts the throwaway keys of zz_testkeys.go for the
// catalog too, so a test job signs its local egg index with the key it
// generated (SPEC-0012 D25); it never trusts a production catalog key.
// testKeyBuild is a constant, so production builds have no path to
// BuiltinKeys here.
func catalogSlots() [2]PublicKey {
	if testKeyBuild {
		return BuiltinKeys
	}
	return CatalogKeys
}

// NewCatalogVerifier returns a verifier for the catalog key slots. The panel
// uses only this constructor for egg indexes. With both slots empty it
// returns ErrKeysMissing.
func NewCatalogVerifier(opts ...Option) (*Verifier, error) {
	slots := catalogSlots()
	return NewVerifier(slots[:], opts...)
}

// CatalogKeyIDs returns the key IDs of both catalog slots as minisign prints
// them, "" for an empty slot.
func CatalogKeyIDs() [2]string {
	var ids [2]string
	for i, k := range catalogSlots() {
		if !k.IsZero() {
			ids[i] = k.KeyID().String()
		}
	}
	return ids
}
