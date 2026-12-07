//go:build linux || darwin

package platform

import (
	"context"
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

// FreeSpace probes the Docker storage filesystem, never the server root.
func FreeSpace(path string) (uint64, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return 0, err
	}
	if stat.Bsize <= 0 || stat.Bsize > 1<<20 {
		return 0, errors.New("disk: invalid filesystem block size")
	}
	return stat.Bavail * uint64(stat.Bsize), nil
}

// DiskProbe returns the free-space probe for disk admission (D21) and the
// path it measures: Docker's reported root, or the dev-only override. It
// probes once so that a daemon whose probe cannot work stops at startup
// instead of failing every later create and start with runtime_failed.
func DiskProbe(dockerRoot, override string) (func(context.Context) (uint64, error), string, error) {
	path := dockerRoot
	if override != "" {
		path = override
	}
	if path == "" {
		return nil, "", errors.New("halvod: Docker reports no root directory; cannot measure the free space of its storage")
	}
	if _, err := FreeSpace(path); err != nil {
		return nil, path, fmt.Errorf("halvod: cannot measure the free space of the Docker storage at %s (%w); if Docker runs in a VM whose root is not a host path, pass --docker-root-dir with --dev", path, err)
	}
	return func(context.Context) (uint64, error) { return FreeSpace(path) }, path, nil
}
