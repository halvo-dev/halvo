//go:build !linux

package legacyvolume

import (
	"context"
	"io"
	"strings"
)

const mountFlags = 0

// LinuxHost is unavailable off Linux: detection reads no mounts and every
// attach fails with ErrUnsupported.
func LinuxHost() Host {
	return Host{
		Runner:    unsupported{},
		Mountinfo: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("")), nil },
		Mount:     func(string, string, string, uintptr) error { return ErrUnsupported },
		Unmount:   func(string) error { return ErrUnsupported },
	}
}

type unsupported struct{}

func (unsupported) Run(context.Context, []string) ([]byte, error) { return nil, ErrUnsupported }
