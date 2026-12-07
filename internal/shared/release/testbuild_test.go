//go:build halvo_testkeys

package release_test

import (
	"os"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/release"
)

// TestTestKeyBuildSlots runs only in the tagged build started by
// TestTestKeysBuild: the slots hold exactly the keys of the generated
// zz_testkeys.go ("," = both empty).
func TestTestKeyBuildSlots(t *testing.T) {
	if !release.TestKeyBuild() || !release.TestKeyBuildConst {
		t.Fatal("TestKeyBuild() = false in a halvo_testkeys build")
	}
	want, ok := os.LookupEnv("HALVO_TEST_EXPECT_KEY_IDS")
	if !ok {
		return // a tagged run of the whole suite; TestTestKeysBuild sets the expectation
	}
	ids := release.BuiltinKeyIDs()
	if got := strings.Join(ids[:], ","); got != want {
		t.Fatalf("BuiltinKeyIDs = %s, want %s", got, want)
	}
}
