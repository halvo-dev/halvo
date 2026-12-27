//go:build !linux

package docker

import (
	"context"
	"errors"
)

// SocketListener is available on Linux only.
func SocketListener(context.Context, string) (int, error) { return 0, errors.ErrUnsupported }
