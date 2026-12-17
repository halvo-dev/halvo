//go:build halvo_testkeys

package release_test

import (
	"os"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/release"
)

// TestCatalogTestKeyBuildSlots runs only in the tagged build started by
// TestCatalogKeysTestBuild: the catalog verifier holds exactly the test keys
// of zz_testkeys.go, never a production catalog key.
func TestCatalogTestKeyBuildSlots(t *testing.T) {
	want, ok := os.LookupEnv("HALVO_TEST_EXPECT_CATALOG_KEY_IDS")
	if !ok {
		return // a tagged run of the whole suite
	}
	ids := release.CatalogKeyIDs()
	if got := strings.Join(ids[:], ","); got != want {
		t.Fatalf("CatalogKeyIDs = %s, want %s", got, want)
	}
	if ids != release.BuiltinKeyIDs() {
		t.Fatalf("CatalogKeyIDs %v differ from the test keys %v", ids, release.BuiltinKeyIDs())
	}
}
