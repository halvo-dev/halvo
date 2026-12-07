//go:build !linux

package platform

import (
	"errors"
	"io"
	"strings"
)

// hostMountinfo is an empty mount table on other systems (development
// only): there are no Halvo mounts to release.
func hostMountinfo() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("")), nil }

func hostUnmount(string) error { return errors.New("unmount: not supported on this system") }
