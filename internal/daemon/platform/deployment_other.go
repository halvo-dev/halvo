//go:build !linux

package platform

import (
	"context"
	"errors"
)

var errImageLinux = errors.New("the Docker image needs Linux")

func socketPeer(context.Context, string) (int, error) { return 0, errImageLinux }

func writableDir(string) error { return errImageLinux }
