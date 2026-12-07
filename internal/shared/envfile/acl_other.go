//go:build !linux

package envfile

import "os"

// Halvo runs on Linux; other systems (development Macs) have no POSIX ACL
// check.
func fileHasACL(*os.File) (bool, error) { return false, nil }

func dirHasACL(string) (bool, error) { return false, nil }
