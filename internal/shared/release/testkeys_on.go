//go:build halvo_testkeys

package release

// testKeyBuild marks a test build (SPEC-0012 D25, D32); release.yml refuses
// to build with this tag and release:sign refuses binaries reporting a test
// key ID.
const testKeyBuild = true

// The generated zz_testkeys.go calls useTestBuildKeys; a tagged build
// without that file leaves the slots empty.
var _ = useTestBuildKeys

// init clears the production slots so a test build never trusts a
// production key. Init functions run in file-name order, so this runs
// before the init of zz_testkeys.go; TestTestKeysBuild checks both cases.
func init() { BuiltinKeys = [2]PublicKey{} }

// useTestBuildKeys replaces both key slots with the given minisign public
// keys (at most two). It exists only with the halvo_testkeys tag and is
// called from the generated, git-ignored zz_testkeys.go. It panics on an
// invalid key so a broken test build never starts.
func useTestBuildKeys(keys ...string) {
	if len(keys) == 0 || len(keys) > len(BuiltinKeys) {
		panic("release: useTestBuildKeys needs one or two keys")
	}
	var slots [2]PublicKey
	for i, k := range keys {
		slots[i] = mustParsePublicKey(k)
	}
	BuiltinKeys = slots
}
