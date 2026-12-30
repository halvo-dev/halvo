//go:build !linux

package platform

import (
	"errors"

	"github.com/halvo/halvo/internal/daemon/platform/config"
)

// newKitDocker is not supported outside Linux.
func newKitDocker(config.Config, bool) (rootlessHost, error) {
	return nil, errors.New("a rootless Docker is only supported on Linux")
}
