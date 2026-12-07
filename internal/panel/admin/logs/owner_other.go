//go:build !unix

package logs

import "io/fs"

// ownedBySelf cannot check ownership on this platform.
func ownedBySelf(fs.FileInfo) bool { return true }
