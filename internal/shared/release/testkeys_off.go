//go:build !halvo_testkeys

package release

// testKeyBuild is false in every build without the halvo_testkeys tag; such
// builds have no code path that replaces BuiltinKeys.
const testKeyBuild = false
