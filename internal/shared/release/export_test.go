package release

import (
	"os"
	"testing"
)

// SetBuiltinKeysForTest is the unexported test hook of SPEC-0012 D4: it
// exists only in this package's test binary and restores the slots after the
// test. Production binaries cannot reach it, and no build flag can.
func SetBuiltinKeysForTest(t testing.TB, keys [2]PublicKey) {
	t.Helper()
	saved := BuiltinKeys
	BuiltinKeys = keys
	t.Cleanup(func() { BuiltinKeys = saved })
}

// MustParsePublicKey exposes the keys.go literal helper to the tests.
var MustParsePublicKey = mustParsePublicKey

// TestKeyBuildConst exposes the build-tag constant.
const TestKeyBuildConst = testKeyBuild

// CheckSignedForTest runs the signature check alone.
func CheckSignedForTest(v *Verifier, data, sigs []byte) error {
	_, err := v.checkSigned(data, sigs)
	return err
}

// SetStateDirFaultsForTest injects failures into the directory open and sync
// that persist Record's rename (SPEC-0012 D48(4)); nil keeps the real call.
func SetStateDirFaultsForTest(sf *StateFile, open func() (*os.File, error), sync func(*os.File) error) {
	if open != nil {
		sf.openDir = open
	}
	if sync != nil {
		sf.syncDir = sync
	}
}
