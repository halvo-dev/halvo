// Package atomicfile is the panel's shorthand for internal/shared/atomicfile
// (GA-11): operator-owned files, mode 0600, missing parent directories
// created 0700.
package atomicfile

import "github.com/halvo/halvo/internal/shared/atomicfile"

// Write replaces the file at path with data through the shared atomic write.
// Paths must come from operator configuration or validated internal
// identifiers.
func Write(path string, data []byte) error {
	return atomicfile.WriteFile(path, data, atomicfile.Options{Perm: 0o600, MkdirPerm: 0o700})
}
