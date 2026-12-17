package release

import "testing"

// SetCatalogKeysForTest replaces the catalog key slots for one test and
// restores them afterwards (TASK-0619). It exists only in this package's
// test binary.
func SetCatalogKeysForTest(t testing.TB, keys [2]PublicKey) {
	t.Helper()
	saved := CatalogKeys
	CatalogKeys = keys
	t.Cleanup(func() { CatalogKeys = saved })
}
