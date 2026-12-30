//go:build linux && halvo_root

package fs

// The root suite runs TestReadOnlyFile* with CAP_SYS_ADMIN, as halvod does.
func init() { readOnlyNeeded = true }
